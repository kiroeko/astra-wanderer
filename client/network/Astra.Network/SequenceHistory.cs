namespace Astra.Network;

internal sealed class SequenceHistory<T>(int capacity)
{
    private readonly (ulong Sequence, T Value)[] _entries = new (ulong, T)[capacity];

    internal int Capacity => _entries.Length;

    internal void Record(ulong sequence, T value) => _entries[sequence % (ulong)Capacity] = (sequence, value);

    internal bool TryGet(ulong sequence, out T value)
    {
        var entry = _entries[sequence % (ulong)Capacity];
        value = entry.Value;
        return sequence != 0 && sequence == entry.Sequence;
    }
}
