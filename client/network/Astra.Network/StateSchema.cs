using System.Reflection;
using System.Text.Json;
using System.Text.Json.Serialization;

namespace Astra.Network;

/// <summary>Shared field definitions for schema-backed room records.</summary>
public sealed class StateSchema
{
    internal sealed record Field(string Name, string Type, bool Interpolate = false, bool Unreliable = false);
    private sealed record Definition(int Version, string Collection, Field[] Fields);
    private static readonly JsonSerializerOptions Options = new()
    {
        PropertyNamingPolicy = JsonNamingPolicy.CamelCase,
        UnmappedMemberHandling = JsonUnmappedMemberHandling.Disallow,
    };
    internal string Collection { get; }
    internal Field[] Fields { get; }

    private StateSchema(Definition definition) => (Collection, Fields) = (definition.Collection, definition.Fields);

    public static StateSchema Parse(string json)
    {
        var spec = JsonSerializer.Deserialize<Definition>(json, Options);
        if (spec is null || spec.Version != 1 || !ValidName(spec.Collection, 32) || spec.Fields is not { Length: > 0 and <= 128 })
            throw new InvalidDataException("Invalid schema version, collection or field count.");
        var names = new HashSet<string>(StringComparer.Ordinal);
        foreach (var field in spec.Fields)
        {
            if (field is null || !ValidName(field.Name, 32) || field.Name.Contains('.') || !names.Add(field.Name) ||
                !ValidType(field.Type) || field.Interpolate && field.Type != "float64")
                throw new InvalidDataException("Invalid or duplicate schema field.");
        }
        return new(spec);
    }

    public StateBinding<T> Bind<T>(GameClient client, string id, int historySize = 64) where T : class, new() =>
        new(this, client, id, historySize);

    internal void CheckContract(Wire.StateContracts contracts)
    {
        var collection = contracts.Collections.SingleOrDefault(c => c.Collection == Collection);
        if (collection == null)
            throw new InvalidDataException($"Room lacks required state collection '{Collection}'.");
        foreach (var field in Fields)
        {
            if (!collection.Fields.TryGetValue(field.Name, out var type))
                throw new InvalidDataException($"Room lacks required state field '{Collection}.{field.Name}'.");
            if (type != field.Type)
                throw new InvalidDataException($"State field '{Collection}.{field.Name}' is '{type}' on the server and '{field.Type}' on the client.");
            if (collection.UnreliableFields.Contains(field.Name) != field.Unreliable)
                throw new InvalidDataException($"State field '{Collection}.{field.Name}' has a different delivery policy on the server.");
        }
    }

    internal static bool ValidName(string? value, int limit) =>
        value is { Length: > 0 } && value.Length <= limit &&
        value.All(c => c is >= 'a' and <= 'z' or >= '0' and <= '9' or '-' or '_' or '.');

    internal static bool ValidType(string? type) => type is "bool" or "int64" or "float64" or "string";

    internal static object ReadValue(string type, ReadOnlySpan<byte> data)
    {
        try
        {
            var reader = new Utf8JsonReader(data);
            if (!reader.Read())
                throw new InvalidDataException("Empty schema field.");
            object? value = type switch
            {
                "bool" when reader.TokenType is JsonTokenType.True or JsonTokenType.False => reader.GetBoolean(),
                "int64" when reader.TokenType == JsonTokenType.Number && reader.TryGetInt64(out var n) => n,
                "float64" when reader.TokenType == JsonTokenType.Number && reader.TryGetDouble(out var n) && double.IsFinite(n) => n,
                "string" when reader.TokenType == JsonTokenType.String => reader.GetString(),
                _ => null,
            };
            if (value == null || reader.Read())
                throw new InvalidDataException($"Invalid {type} schema field.");
            return value;
        }
        catch (JsonException e)
        {
            throw new InvalidDataException("Malformed JSON schema field.", e);
        }
        catch (InvalidOperationException e)
        {
            throw new InvalidDataException($"Invalid {type} schema field.", e);
        }
    }
}

/// <summary>Binds public writable properties and fields to an authoritative room object.</summary>
public sealed class StateBinding<T> : IDisposable where T : class, new()
{
    private readonly GameClient _client;
    private readonly StateSchema _schema;
    private readonly SnapshotTimeline<FieldValue[]> _timeline;
    private readonly Member[] _members;
    private readonly int _historySize;
    private FieldValue[]? _values;
    private T? _latest;
    private bool _disposed;

    /// <summary>The current typed authoritative snapshot. Consumers should treat it as read-only.</summary>
    public T? Latest => _client.RecordsReady && !_disposed ? _latest : null;
    /// <summary>Fires with the source tick and consumption watermark after reading each record update.</summary>
    public event Action<AuthorityUpdate>? Updated;

    internal StateBinding(StateSchema schema, GameClient client, string id, int historySize)
    {
        if (!StateSchema.ValidName(id, 48))
            throw new ArgumentException("Invalid schema object id.", nameof(id));
        _client = client;
        _schema = schema;
        _historySize = historySize;
        _timeline = new(historySize);
        _members = schema.Fields.Select(field => BindMember(schema.Collection, id, field)).ToArray();
        if (client.State == ClientState.Active)
        {
            schema.CheckContract(client.ActiveStateContracts);
            if (client.RecordsReady)
                ReadAuthority(new(client.RecordsTick, AuthorityStream.Records, true) { ConsumedInputSequence = client.RecordsInputAcknowledged });
        }
        client.CheckingStateContracts += schema.CheckContract;
        client.AuthorityUpdated += ReadAuthority;
        if (_members.Any(member => member.Field.Unreliable))
            client.RecordProjectionUpdated += ReadProjection;
    }

    public bool RenderInto(double tick, T target)
    {
        if (!_client.RecordsReady || _disposed)
            return false;
        _timeline.Advance(tick);
        if (!_timeline.TrySample(out var sample))
            return false;
        var present = false;
        for (var i = 0; i < _members.Length; i++)
        {
            var member = _members[i];
            object? value;
            if (member.Field.Unreliable)
            {
                value = null;
                if (member.Projection is { } timeline)
                {
                    timeline.Advance(tick);
                    if (timeline.TrySample(out var projected))
                        value = RenderValue(member.Field, projected.From.State, projected.To.State, projected.Fraction);
                }
            }
            else
                value = RenderValue(member.Field, sample.From.State[i].Value, sample.To.State[i].Value, sample.Fraction);
            present |= value != null;
            member.Set(target, value);
        }
        return present;
    }

    private void ReadAuthority(AuthorityUpdate update)
    {
        if (update.Stream != AuthorityStream.Records)
            return;
        var values = _values ?? new FieldValue[_members.Length];
        for (var i = 0; i < _members.Length; i++)
        {
            var member = _members[i];
            var present = _client.Records.TryGetValue(member.Key, out var data);
            if (_values != null && _values[i].Encoded.Equals(data) && present == (_values[i].Value != null))
                continue;
            if (ReferenceEquals(values, _values))
                values = (FieldValue[])values.Clone();
            values[i] = present ? new(data, StateSchema.ReadValue(member.Field.Type, data.Span)) : default;
        }
        if (!ReferenceEquals(values, _values))
        {
            _values = values;
            _latest = values.Any(field => field.Value != null) ? new T() : null;
            if (_latest != null)
                for (var i = 0; i < _members.Length; i++)
                    _members[i].Set(_latest, values[i].Value);
        }
        if (update.Baseline)
            _timeline.Reset(update.Tick, values);
        else
            _timeline.Insert(update.Tick, values);
        for (var i = 0; i < _members.Length; i++)
        {
            var member = _members[i];
            if (!member.Field.Unreliable)
                continue;
            if (!_client.TryGetProjectedRecord(member.Key, out var projected))
                member.Projection = null;
            else if (update.Baseline || member.Projection == null || member.AnchorTick != projected.AnchorTick)
            {
                member.AnchorTick = projected.AnchorTick;
                member.Projection ??= new(_historySize);
                member.Projection.Reset(projected.AnchorTick, values[i].Value!);
                if (projected.Tick > projected.AnchorTick)
                    member.Projection.Insert(projected.Tick, StateSchema.ReadValue(member.Field.Type, projected.Data.Span));
            }
        }
        Updated?.Invoke(update);
    }

    private void ReadProjection(ulong tick)
    {
        foreach (var member in _members)
        {
            if (member.Projection is { } timeline && _client.TryGetProjectedRecord(member.Key, out var projected) &&
                projected.AnchorTick == member.AnchorTick && projected.Tick == tick)
                timeline.Insert(tick, StateSchema.ReadValue(member.Field.Type, projected.Data.Span));
        }
    }

    private static object? RenderValue(StateSchema.Field field, object? from, object? to, double fraction) =>
        field.Interpolate && from is double a && to is double b ? a * (1 - fraction) + b * fraction : from;

    private sealed record Member(RoomRecordKey Key, StateSchema.Field Field, Action<T, object?> Set)
    {
        internal ulong AnchorTick;
        internal SnapshotTimeline<object>? Projection;
    }
    private readonly record struct FieldValue(ReadOnlyMemory<byte> Encoded, object? Value);

    private static Member BindMember(string collection, string id, StateSchema.Field field)
    {
        var key = new RoomRecordKey(collection, id + "." + field.Name);
        if (key.Id.Length > 48)
            throw new ArgumentException($"Schema field id is too long: {key.Id}.");
        var candidates = typeof(T).GetMembers(BindingFlags.Public | BindingFlags.Instance)
            .Where(m => m is PropertyInfo or FieldInfo && m.GetCustomAttribute<JsonIgnoreAttribute>() == null)
            .Where(m => (m.GetCustomAttribute<JsonPropertyNameAttribute>()?.Name ?? m.Name.ToLowerInvariant()) == field.Name)
            .ToArray();
        if (candidates.Length != 1)
            throw new ArgumentException($"Missing or ambiguous member for {key.Id} on {typeof(T)}.");
        Type memberType;
        Action<T, object?> set;
        switch (candidates[0])
        {
            case PropertyInfo p when p.SetMethod is { IsPublic: true } && p.GetIndexParameters().Length == 0:
                memberType = p.PropertyType;
                set = p.SetValue;
                break;
            case FieldInfo f when !f.IsInitOnly:
                memberType = f.FieldType;
                set = f.SetValue;
                break;
            default:
                throw new ArgumentException($"Schema member {key.Id} must be writable.");
        }
        var expected = field.Type switch
        {
            "bool" => typeof(bool), "int64" => typeof(long), "float64" => typeof(double), _ => typeof(string),
        };
        if ((Nullable.GetUnderlyingType(memberType) ?? memberType) != expected)
            throw new ArgumentException($"Member {key.Id} must match schema type {field.Type}.");
        return new(key, field, set);
    }

    public void Dispose()
    {
        _client.CheckingStateContracts -= _schema.CheckContract;
        _client.AuthorityUpdated -= ReadAuthority;
        _client.RecordProjectionUpdated -= ReadProjection;
        _disposed = true;
        _latest = null;
    }
}
