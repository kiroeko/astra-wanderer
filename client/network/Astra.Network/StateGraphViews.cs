using System.Collections;
using System.Diagnostics.CodeAnalysis;

namespace Astra.Network;

/// <summary>A generated read-only view of a node in the current graph.</summary>
public abstract class StateGraphNodeView(StateGraphNode node)
{
    protected StateGraphNode Node { get; } = node;
    public string Id => Node.Id;
    public bool IsPresent => Node.IsPresent;
}

/// <summary>Typed access to all roots in the current seat's committed graph.</summary>
public sealed class StateGraphBinding<TView> : IDisposable where TView : StateGraphNodeView
{
    private readonly StateGraphBinding _binding;
    public IReadOnlyDictionary<string, TView> Roots { get; }

    internal StateGraphBinding(StateGraphBinding binding, Func<StateGraphNode, TView> view)
    {
        _binding = binding;
        Roots = StateGraphViews.Map(binding.Roots, view);
    }

    public TView? FindRoot(string id) => Roots.GetValueOrDefault(id);

    public event Action<AuthorityUpdate> Updated
    {
        add => _binding.Updated += value;
        remove => _binding.Updated -= value;
    }

    public event Action<StateGraphUpdate> Changed
    {
        add => _binding.Changed += value;
        remove => _binding.Changed -= value;
    }

    public void Dispose() => _binding.Dispose();
}

internal static class StateGraphViews
{
    internal static IReadOnlyDictionary<string, TView> Map<TView>(IReadOnlyDictionary<string, StateGraphNode> nodes,
        Func<StateGraphNode, TView> view) where TView : StateGraphNodeView => new NodeMap<TView>(nodes, view);

    internal static IReadOnlyList<TView> List<TView>(IReadOnlyList<StateGraphNode> nodes,
        Func<StateGraphNode, TView> view) where TView : StateGraphNodeView => new NodeList<TView>(nodes, view);

    private sealed class NodeMap<TView>(IReadOnlyDictionary<string, StateGraphNode> nodes, Func<StateGraphNode, TView> view)
        : IReadOnlyDictionary<string, TView> where TView : StateGraphNodeView
    {
        public int Count => nodes.Count;
        public IEnumerable<string> Keys => nodes.Keys;
        public IEnumerable<TView> Values => nodes.Values.Select(view);
        public TView this[string key] => view(nodes[key]);
        public bool ContainsKey(string key) => nodes.ContainsKey(key);

        public bool TryGetValue(string key, [MaybeNullWhen(false)] out TView value)
        {
            if (nodes.TryGetValue(key, out var node))
            {
                value = view(node);
                return true;
            }
            value = null;
            return false;
        }

        public IEnumerator<KeyValuePair<string, TView>> GetEnumerator()
        {
            foreach (var (key, node) in nodes)
                yield return new(key, view(node));
        }

        IEnumerator IEnumerable.GetEnumerator() => GetEnumerator();
    }

    private sealed class NodeList<TView>(IReadOnlyList<StateGraphNode> nodes, Func<StateGraphNode, TView> view)
        : IReadOnlyList<TView> where TView : StateGraphNodeView
    {
        public int Count => nodes.Count;
        public TView this[int index] => view(nodes[index]);
        public IEnumerator<TView> GetEnumerator() => nodes.Select(view).GetEnumerator();
        IEnumerator IEnumerable.GetEnumerator() => GetEnumerator();
    }
}
