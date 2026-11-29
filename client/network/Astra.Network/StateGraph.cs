using System.Collections.ObjectModel;
using System.Diagnostics.CodeAnalysis;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Text.Json.Serialization;
using Astra.Network.Wire;

namespace Astra.Network;

/// <summary>Shared declaration of the node types and relationships in a room state graph.</summary>
public sealed class StateGraph
{
    internal sealed record Field(string Name, string Type, string? Target = null)
    {
        internal bool IsRelationship => Type is "ref" or "map" or "list";
    }

    private sealed record Definition(int Version, string Collection, string Root, Dictionary<string, Field[]> Types);
    private static readonly JsonSerializerOptions Options = new()
    {
        PropertyNamingPolicy = JsonNamingPolicy.CamelCase,
        PropertyNameCaseInsensitive = true,
        UnmappedMemberHandling = JsonUnmappedMemberHandling.Disallow,
    };

    internal string Collection { get; }
    internal string RootType { get; }
    private readonly Dictionary<string, Dictionary<string, Field>> _types;
    private readonly byte[] _fingerprint;

    private StateGraph(Definition spec, Dictionary<string, Dictionary<string, Field>> types, byte[] fingerprint)
    {
        Collection = spec.Collection;
        RootType = spec.Root;
        _types = types;
        _fingerprint = fingerprint;
    }

    public static StateGraph Parse(string json)
    {
        Definition? spec;
        try
        {
            spec = JsonSerializer.Deserialize<Definition>(json, Options);
        }
        catch (JsonException error)
        {
            throw new InvalidDataException("Malformed state graph declaration.", error);
        }
        if (spec is null || spec.Version != 1 || !StateSchema.ValidName(spec.Collection, 32) || !ValidSegment(spec.Root) ||
            spec.Types is not { Count: > 0 and <= 128 } || !spec.Types.ContainsKey(spec.Root))
            throw new InvalidDataException("Invalid state graph version, collection, root or type count.");

        var types = new Dictionary<string, Dictionary<string, Field>>(StringComparer.Ordinal);
        foreach (var (type, fields) in spec.Types)
        {
            if (!ValidSegment(type) || fields is not { Length: <= 128 })
                throw new InvalidDataException($"Invalid state graph type '{type}'.");
            var declared = new Dictionary<string, Field>(StringComparer.Ordinal);
            foreach (var field in fields)
            {
                if (field is null || !ValidSegment(field.Name) || !declared.TryAdd(field.Name, field) ||
                    (StateSchema.ValidType(field.Type) ? !string.IsNullOrEmpty(field.Target) :
                        field.Type is not ("ref" or "map" or "list") || !ValidSegment(field.Target) || !spec.Types.ContainsKey(field.Target)))
                    throw new InvalidDataException($"Invalid or duplicate field on state graph type '{type}'.");
            }
            types.Add(type, declared);
        }
        return new(spec, types, SHA256.HashData(Encoding.UTF8.GetBytes(json)));
    }

    /// <summary>Maintain a read-only graph in the client's latest reliable record view.</summary>
    public StateGraphBinding Bind(GameClient client) => new(this, client);

    internal void CheckContract(StateContracts contracts)
    {
        var collection = contracts.Collections.SingleOrDefault(contract => contract.Collection == Collection);
        if (collection is null || !collection.GraphFingerprint.Span.SequenceEqual(_fingerprint) ||
            collection.Fields.Count != 0 || collection.UnreliableFields.Count != 0)
            throw new InvalidDataException($"Room lacks matching state graph '{Collection}'.");
    }

    internal Dictionary<string, Field> Fields(string type) => _types.TryGetValue(type, out var fields)
        ? fields : throw new InvalidDataException($"Undeclared state graph type '{type}'.");

    internal static bool ValidSegment([NotNullWhen(true)] string? value) =>
        StateSchema.ValidName(value, 32) && !value!.Contains('.');
}

/// <summary>The latest graph roots in the current seat's committed record view.</summary>
public sealed class StateGraphBinding : IDisposable
{
    private readonly StateGraph _schema;
    private readonly GameClient _client;
    private readonly StateGraphReplica _replica;
    private bool _changed, _disposed;

    public IReadOnlyDictionary<string, StateGraphNode> Roots => _replica.Roots;
    public StateGraphNode? FindRoot(string id) => Roots.GetValueOrDefault(id);

    /// <summary>Reports a baseline or graph change after all records for that tick are committed.</summary>
    public event Action<AuthorityUpdate>? Updated;

    internal StateGraphBinding(StateGraph schema, GameClient client)
    {
        _schema = schema;
        _client = client;
        _replica = new(schema);
        if (client.State == ClientState.Active)
        {
            schema.CheckContract(client.ActiveStateContracts);
            if (client.RecordsReady)
                _replica.Apply(client.Records, Array.Empty<RoomRecordKey>());
        }
        client.CheckingStateContracts += schema.CheckContract;
        client.CommittedRecords += ReadCommittedRecords;
        client.ResettingRecords += Reset;
        client.AuthorityUpdated += PublishUpdate;
    }

    private void ReadCommittedRecords(bool baseline, IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>> values,
        IReadOnlyCollection<RoomRecordKey> removed) => _changed = _replica.Apply(values, removed) || baseline;

    private void PublishUpdate(AuthorityUpdate update)
    {
        if (update.Stream == AuthorityStream.Records && _changed)
        {
            _changed = false;
            Updated?.Invoke(update);
        }
    }

    private void Reset()
    {
        _replica.Reset();
        _changed = false;
    }

    public void Dispose()
    {
        if (_disposed)
            return;
        _disposed = true;
        _client.CheckingStateContracts -= _schema.CheckContract;
        _client.CommittedRecords -= ReadCommittedRecords;
        _client.ResettingRecords -= Reset;
        _client.AuthorityUpdated -= PublishUpdate;
        Reset();
    }
}

/// <summary>A node retains its identity while present in this client's view.</summary>
public sealed class StateGraphNode
{
    private static readonly IReadOnlyDictionary<string, StateGraphNode> EmptyMap =
        new ReadOnlyDictionary<string, StateGraphNode>(new Dictionary<string, StateGraphNode>());
    private readonly Dictionary<string, StateGraph.Field> _fields;

    internal Dictionary<string, object>? Values { get; set; }
    public string Id { get; }
    public string Type { get; }
    public bool IsPresent => Values is not null;

    internal StateGraphNode(string id, string type, Dictionary<string, StateGraph.Field> fields) =>
        (Id, Type, _fields) = (id, type, fields);

    public T? Get<T>(string field) => TryGet<T>(field, out var value) ? value : default;

    public bool TryGet<T>(string field, [MaybeNullWhen(false)] out T value)
    {
        if (!_fields.TryGetValue(field, out var definition) || definition.IsRelationship)
            throw new ArgumentException($"'{Type}.{field}' is not a scalar graph field.", nameof(field));
        var expected = definition.Type switch
        {
            "bool" => typeof(bool), "int64" => typeof(long), "float64" => typeof(double), _ => typeof(string),
        };
        if ((Nullable.GetUnderlyingType(typeof(T)) ?? typeof(T)) != expected)
            throw new ArgumentException($"'{Type}.{field}' requires scalar type {definition.Type}.", nameof(field));
        if (Values?.TryGetValue(field, out var stored) == true && stored is T typed)
        {
            value = typed;
            return true;
        }
        value = default;
        return false;
    }

    public StateGraphNode? Reference(string field) => ReadRelationship<StateGraphNode>(field, "ref");

    public IReadOnlyDictionary<string, StateGraphNode> Map(string field) =>
        ReadRelationship<IReadOnlyDictionary<string, StateGraphNode>>(field, "map") ?? EmptyMap;

    public IReadOnlyList<StateGraphNode> List(string field) =>
        ReadRelationship<IReadOnlyList<StateGraphNode>>(field, "list") ?? Array.Empty<StateGraphNode>();

    private T? ReadRelationship<T>(string field, string kind) where T : class
    {
        if (!_fields.TryGetValue(field, out var definition) || definition.Type != kind)
            throw new ArgumentException($"'{Type}.{field}' is not a {kind} graph field.", nameof(field));
        return Values?.GetValueOrDefault(field) as T;
    }
}
