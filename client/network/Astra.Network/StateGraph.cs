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
    internal sealed record Field(string Name, string Type, string? Target = null, bool Optional = false)
    {
        internal bool IsRelationship => Type is "ref" or "map" or "list";
        internal bool IsCollection => Type is "map" or "list" or "values";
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
                    !ValidField(field, spec.Types))
                    throw new InvalidDataException($"Invalid or duplicate field on state graph type '{type}'.");
            }
            types.Add(type, declared);
        }
        return new(spec, types, SHA256.HashData(Encoding.UTF8.GetBytes(json)));
    }

    private static bool ValidField(Field field, Dictionary<string, Field[]> types)
    {
        if (field.IsRelationship)
            return !field.Optional && ValidSegment(field.Target) && types.ContainsKey(field.Target);
        if (field.Type == "values")
            return !field.Optional && string.IsNullOrEmpty(field.Target);
        return StateSchema.ValidType(field.Type) && string.IsNullOrEmpty(field.Target);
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
    private List<StateGraphChange>? _pendingChanges;
    private bool _disposed;

    public IReadOnlyDictionary<string, StateGraphNode> Roots => _replica.Roots;
    public StateGraphNode? FindRoot(string id) => Roots.GetValueOrDefault(id);

    /// <summary>Reports a baseline or graph change after all records for that tick are committed.</summary>
    public event Action<AuthorityUpdate>? Updated;

    /// <summary>Reports changed graph keys after the complete batch is committed.</summary>
    public event Action<StateGraphUpdate>? Changed;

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
        IReadOnlyCollection<RoomRecordKey> removed)
    {
        List<StateGraphChange> changes = [];
        _pendingChanges = _replica.Apply(values, removed, changes, includeAllChanges: Changed is not null) || baseline
            ? changes : null;
    }

    private void PublishUpdate(AuthorityUpdate update)
    {
        if (update.Stream != AuthorityStream.Records || _pendingChanges is not { } changes)
            return;
        _pendingChanges = null;
        foreach (var change in changes)
            change.Node.Notify(update, change);
        if (changes.Count != 0 || update.Baseline)
            Changed?.Invoke(new(update, changes.AsReadOnly()));
        Updated?.Invoke(update);
    }

    private void Reset()
    {
        _replica.Reset();
        _pendingChanges = null;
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

public enum StateGraphChangeKind { Added, Updated, Removed }

/// <summary>
/// A committed graph change. A null field identifies a node marker.
/// Collection entries carry a map key or a zero-based list index.
/// </summary>
public readonly record struct StateGraphChange(string RootId, StateGraphNode Node, string? Field, string? EntryKey,
    StateGraphChangeKind Kind);

/// <summary>All graph changes from one authoritative record commit.</summary>
public readonly record struct StateGraphUpdate(AuthorityUpdate Authority, IReadOnlyList<StateGraphChange> Changes);

/// <summary>A node retains its identity while present in this client's view.</summary>
public sealed class StateGraphNode
{
    private static readonly IReadOnlyDictionary<string, StateGraphNode> EmptyMap =
        new ReadOnlyDictionary<string, StateGraphNode>(new Dictionary<string, StateGraphNode>());
    private static readonly IReadOnlyDictionary<string, StateGraphValue> EmptyValues =
        new ReadOnlyDictionary<string, StateGraphValue>(new Dictionary<string, StateGraphValue>());
    private readonly Dictionary<string, StateGraph.Field> _fields;
    private StateGraphNodeView? _view;
    private event Action<AuthorityUpdate, StateGraphChange>? Observers;

    internal Dictionary<string, object>? Values { get; set; }
    public string Id { get; }
    public string Type { get; }
    public bool IsPresent => Values is not null;

    internal StateGraphNode(string id, string type, Dictionary<string, StateGraph.Field> fields) =>
        (Id, Type, _fields) = (id, type, fields);

    internal TView View<TView>(Func<StateGraphNode, TView> create) where TView : StateGraphNodeView =>
        (TView)(_view ??= create(this));

    /// <summary>
    /// Observe commits to this node's field, including its collection entries.
    /// A removal leaves the node or field absent by the time the observer runs.
    /// </summary>
    public IDisposable Watch(string field, Action<AuthorityUpdate, StateGraphChange> observer)
    {
        ArgumentNullException.ThrowIfNull(observer);
        if (!_fields.ContainsKey(field))
            throw new ArgumentException($"'{Type}.{field}' is not a graph field.", nameof(field));
        if (!IsPresent)
            throw new InvalidOperationException("Cannot watch a node outside the current graph view.");
        Action<AuthorityUpdate, StateGraphChange> filter = (update, change) =>
        {
            if (change.Field == field)
                observer(update, change);
        };
        Observers += filter;
        return new WatchSubscription(this, filter);
    }

    internal void Notify(AuthorityUpdate update, StateGraphChange change) => Observers?.Invoke(update, change);
    internal bool IsWatched => Observers is not null;

    private sealed class WatchSubscription(StateGraphNode node, Action<AuthorityUpdate, StateGraphChange> filter) : IDisposable
    {
        private StateGraphNode? _node = node;

        public void Dispose()
        {
            if (_node is { } observed)
            {
                observed.Observers -= filter;
                _node = null;
            }
        }
    }

    public T? Get<T>(string field) => TryGet<T>(field, out var value) ? value : default;

    internal T Require<T>(string field) => TryGet<T>(field, out var value) ? value :
        throw new InvalidDataException($"Required graph field '{Type}.{field}' is absent.");

    public bool TryGet<T>(string field, [MaybeNullWhen(false)] out T value)
    {
        if (!_fields.TryGetValue(field, out var definition) || !StateSchema.ValidType(definition.Type))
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

    public IReadOnlyDictionary<string, StateGraphValue> ValuesMap(string field) =>
        ReadRelationship<IReadOnlyDictionary<string, StateGraphValue>>(field, "values") ?? EmptyValues;

    private T? ReadRelationship<T>(string field, string kind) where T : class
    {
        if (!_fields.TryGetValue(field, out var definition) || definition.Type != kind)
            throw new ArgumentException($"'{Type}.{field}' is not a {kind} graph field.", nameof(field));
        return Values?.GetValueOrDefault(field) as T;
    }
}
