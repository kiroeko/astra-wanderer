using System.Collections.ObjectModel;
using System.Globalization;

namespace Astra.Network;

internal sealed class StateGraphReplica
{
    private const int MaxRootRecords = 4096;
    private static readonly FieldPath TypeMarker = new(null, null);
    private readonly StateGraph _schema;
    private readonly Dictionary<string, RootView> _views = new(StringComparer.Ordinal);
    private readonly Dictionary<string, StateGraphNode> _roots = new(StringComparer.Ordinal);

    private readonly record struct FieldPath(string? Field, string? Entry);
    private readonly record struct Change(string Node, FieldPath Path, ReadOnlyMemory<byte>? Value);
    private sealed record NodeView(StateGraphNode Node, Dictionary<FieldPath, ReadOnlyMemory<byte>> Records);
    private sealed record RootView(Dictionary<string, NodeView> Nodes, int RecordCount);
    private sealed record RootUpdate(string Id, RootView View, Dictionary<string, NodeView?> Replacements,
        Dictionary<string, Dictionary<string, object>> Values);

    internal StateGraphReplica(StateGraph schema)
    {
        _schema = schema;
        Roots = new ReadOnlyDictionary<string, StateGraphNode>(_roots);
    }

    internal IReadOnlyDictionary<string, StateGraphNode> Roots { get; }

    internal void Reset()
    {
        foreach (var root in _views.Values)
            foreach (var node in root.Nodes.Values)
                node.Node.Values = null;
        _views.Clear();
        _roots.Clear();
    }

    internal bool Apply(IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>> upserts, IReadOnlyCollection<RoomRecordKey> removed,
        List<StateGraphChange>? notifications = null, bool includeAllChanges = true)
    {
        Dictionary<string, List<Change>>? changes = null;
        foreach (var key in removed)
            if (key.Collection == _schema.Collection)
                Stage(ref changes, key, null);
        foreach (var (key, data) in upserts)
            if (key.Collection == _schema.Collection)
                Stage(ref changes, key, data);
        if (changes is null)
            return false;

        // Resolve and validate every changed root before publishing any of them.
        var updates = new List<RootUpdate>(changes.Count);
        foreach (var (root, records) in changes)
            updates.Add(Prepare(root, records));
        foreach (var update in updates)
        {
            if (notifications is not null)
                CollectChanges(update, changes[update.Id], notifications, includeAllChanges);
            Commit(update);
        }
        return true;
    }

    private void CollectChanges(RootUpdate update, List<Change> changes, List<StateGraphChange> notifications, bool includeAllChanges)
    {
        var before = _views.GetValueOrDefault(update.Id);
        foreach (var change in changes)
        {
            var previous = before?.Nodes.GetValueOrDefault(change.Node);
            var next = update.Replacements[change.Node];
            var observed = change.Value.HasValue ? next!.Node : previous!.Node;
            if (!includeAllChanges && !observed.IsWatched)
                continue;
            ReadOnlyMemory<byte> prior = default;
            var hadKey = previous?.Records.TryGetValue(change.Path, out prior) == true;
            if (change.Value is { } current)
            {
                if (hadKey && current.Span.SequenceEqual(prior.Span))
                    continue;
                notifications.Add(new(update.Id, observed, change.Path.Field, change.Path.Entry,
                    hadKey ? StateGraphChangeKind.Updated : StateGraphChangeKind.Added));
            }
            else
            {
                notifications.Add(new(update.Id, observed, change.Path.Field, change.Path.Entry,
                    StateGraphChangeKind.Removed));
            }
        }
    }

    private static void Stage(ref Dictionary<string, List<Change>>? changes, RoomRecordKey key, ReadOnlyMemory<byte>? data)
    {
        var parts = key.Id.Split('.');
        if (key.Id.Length > 48 || parts.Length is < 2 or > 4 || parts.Any(part => !StateGraph.ValidSegment(part)))
            throw new InvalidDataException($"Invalid state graph record '{key.Id}'.");
        changes ??= new(StringComparer.Ordinal);
        if (!changes.TryGetValue(parts[0], out var records))
        {
            records = [];
            changes.Add(parts[0], records);
        }
        records.Add(new(parts[1], new(parts.Length > 2 ? parts[2] : null, parts.Length > 3 ? parts[3] : null), data));
    }

    private RootUpdate Prepare(string id, List<Change> changes)
    {
        var previous = _views.GetValueOrDefault(id);
        var replacements = new Dictionary<string, NodeView?>(StringComparer.Ordinal);
        var recordCount = previous?.RecordCount ?? 0;
        bool topologyChanged = previous is null;

        foreach (var group in changes.GroupBy(change => change.Node, StringComparer.Ordinal))
        {
            var before = previous?.Nodes.GetValueOrDefault(group.Key);
            var records = before is null ? new() : new Dictionary<FieldPath, ReadOnlyMemory<byte>>(before.Records);
            foreach (var change in group)
            {
                if (change.Value is { } value)
                    records[change.Path] = value;
                else if (!records.Remove(change.Path))
                    throw new InvalidDataException($"Unknown state graph removal in '{id}.{group.Key}'.");
            }
            recordCount += records.Count - (before?.Records.Count ?? 0);
            if (records.Count == 0)
            {
                replacements.Add(group.Key, null);
                topologyChanged = true;
                continue;
            }
            if (!records.TryGetValue(TypeMarker, out var marker))
                throw new InvalidDataException($"State graph node '{id}.{group.Key}' has no type marker.");
            var type = (string)StateSchema.ReadValue("string", marker.Span);
            var fields = _schema.Fields(type);
            var node = before is not null && before.Node.Type == type ? before.Node : new StateGraphNode(group.Key, type, fields);
            topologyChanged |= node != before?.Node || group.Any(change => change.Path.Field is { } field &&
                fields.TryGetValue(field, out var definition) && definition.IsRelationship);
            replacements.Add(group.Key, new(node, records));
        }
        if (recordCount > MaxRootRecords)
            throw new InvalidDataException($"State graph root '{id}' exceeds its record limit.");

        var nodes = previous?.Nodes ?? new(StringComparer.Ordinal);
        if (topologyChanged)
        {
            nodes = new(nodes, StringComparer.Ordinal);
            foreach (var (nodeId, replacement) in replacements)
                if (replacement is null)
                    nodes.Remove(nodeId);
                else
                    nodes[nodeId] = replacement;
        }
        var values = new Dictionary<string, Dictionary<string, object>>(StringComparer.Ordinal);
        foreach (var (nodeId, replacement) in replacements)
            if (replacement is not null)
                values.Add(nodeId, ReadNode(replacement, nodes));

        if (topologyChanged && nodes.Count != 0)
            CheckTopology(id, nodes, values);
        return new(id, new(nodes, recordCount), replacements, values);
    }

    private Dictionary<string, object> ReadNode(NodeView view, Dictionary<string, NodeView> nodes)
    {
        var shape = _schema.Fields(view.Node.Type);
        var values = new Dictionary<string, object>(StringComparer.Ordinal);
        Dictionary<string, Dictionary<string, StateGraphNode>>? collections = null;
        Dictionary<string, Dictionary<string, StateGraphValue>>? scalarCollections = null;
        foreach (var (path, encoded) in view.Records)
        {
            if (path.Field is null)
                continue;
            if (!shape.TryGetValue(path.Field, out var field))
                throw new InvalidDataException($"Undeclared state graph field '{view.Node.Type}.{path.Field}'.");
            if (field.IsCollection != (path.Entry is not null))
                throw new InvalidDataException($"Invalid entry on state graph field '{view.Node.Type}.{path.Field}'.");
            if (field.Type == "values")
            {
                scalarCollections ??= new(StringComparer.Ordinal);
                if (!scalarCollections.TryGetValue(field.Name, out var scalarEntries))
                {
                    scalarEntries = new(StringComparer.Ordinal);
                    scalarCollections.Add(field.Name, scalarEntries);
                }
                scalarEntries.Add(path.Entry!, StateGraphValue.Read(encoded.Span));
                continue;
            }
            if (!field.IsRelationship)
            {
                values.Add(field.Name, StateSchema.ReadValue(field.Type, encoded.Span));
                continue;
            }
            var targetId = (string)StateSchema.ReadValue("string", encoded.Span);
            if (!nodes.TryGetValue(targetId, out var target) || target.Node.Type != field.Target)
                throw new InvalidDataException($"Invalid target '{targetId}' on state graph field '{view.Node.Type}.{field.Name}'.");
            if (path.Entry is null)
            {
                values.Add(field.Name, target.Node);
                continue;
            }
            collections ??= new(StringComparer.Ordinal);
            if (!collections.TryGetValue(field.Name, out var entries))
            {
                entries = new(StringComparer.Ordinal);
                collections.Add(field.Name, entries);
            }
            entries.Add(path.Entry, target.Node);
        }

        if (collections is not null)
            foreach (var (name, entries) in collections)
                values.Add(name, shape[name].Type == "map"
                    ? new ReadOnlyDictionary<string, StateGraphNode>(entries) : ReadList(entries));
        if (scalarCollections is not null)
            foreach (var (name, entries) in scalarCollections)
                values.Add(name, new ReadOnlyDictionary<string, StateGraphValue>(entries));
        return values;
    }

    private static IReadOnlyList<StateGraphNode> ReadList(Dictionary<string, StateGraphNode> entries)
    {
        var list = new StateGraphNode[entries.Count];
        foreach (var (key, node) in entries)
        {
            if ((key.Length > 1 && key[0] == '0') || !int.TryParse(key, NumberStyles.None, CultureInfo.InvariantCulture, out var index) ||
                index >= list.Length)
                throw new InvalidDataException("State graph list indices must be canonical and consecutive.");
            list[index] = node;
        }
        return Array.AsReadOnly(list);
    }

    private void CheckTopology(string rootId, Dictionary<string, NodeView> nodes,
        Dictionary<string, Dictionary<string, object>> values)
    {
        if (!nodes.TryGetValue(rootId, out var root) || root.Node.Type != _schema.RootType)
            throw new InvalidDataException($"State graph root '{rootId}' has the wrong node type or is absent.");
        var reached = new HashSet<string>(StringComparer.Ordinal);
        var next = new Queue<StateGraphNode>();
        Enqueue(root.Node);
        while (next.TryDequeue(out var node))
            foreach (var value in (values.GetValueOrDefault(node.Id) ?? node.Values!).Values)
                switch (value)
                {
                    case StateGraphNode reference:
                        Enqueue(reference);
                        break;
                    case IReadOnlyDictionary<string, StateGraphNode> map:
                        foreach (var item in map.Values)
                            Enqueue(item);
                        break;
                    case IReadOnlyList<StateGraphNode> list:
                        foreach (var item in list)
                            Enqueue(item);
                        break;
                }
        if (reached.Count != nodes.Count)
            throw new InvalidDataException($"State graph root '{rootId}' contains unreachable nodes.");

        void Enqueue(StateGraphNode candidate)
        {
            if (!nodes.TryGetValue(candidate.Id, out var node) || candidate != node.Node)
                throw new InvalidDataException($"State graph root '{rootId}' refers to missing node '{candidate.Id}'.");
            if (reached.Add(candidate.Id))
                next.Enqueue(candidate);
        }
    }

    private void Commit(RootUpdate update)
    {
        var previous = _views.GetValueOrDefault(update.Id);
        foreach (var (key, replacement) in update.Replacements)
        {
            if (previous?.Nodes.TryGetValue(key, out var old) == true && old.Node != replacement?.Node)
                old.Node.Values = null;
            if (replacement is null)
                continue;
            replacement.Node.Values = update.Values[key];
            update.View.Nodes[key] = replacement;
        }

        if (update.View.Nodes.Count == 0)
        {
            _views.Remove(update.Id);
            _roots.Remove(update.Id);
        }
        else
        {
            _views[update.Id] = update.View;
            _roots[update.Id] = update.View.Nodes[update.Id].Node;
        }
    }
}
