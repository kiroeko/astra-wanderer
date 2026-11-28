namespace Astra.Network;

public readonly record struct TimedSnapshot<T>(ulong Tick, T State);
public readonly record struct SnapshotSample<T>(TimedSnapshot<T> From, TimedSnapshot<T> To, double Fraction)
{
    public bool Extrapolated => Fraction > 1;
}

/// <summary>Maintains a bounded timeline of immutable snapshots for any replicated state.</summary>
/// <remarks>The caller chooses how to interpolate discontinuous or missing values in the returned sample.</remarks>
public sealed class SnapshotTimeline<T>
{
    private readonly List<TimedSnapshot<T>> _frames;
    private readonly int _capacity;
    private readonly uint _extrapolationTicks;

    public SnapshotTimeline(int capacity, uint extrapolationTicks = 0)
    {
        if (capacity is < 2 or > 16_384)
            throw new ArgumentOutOfRangeException(nameof(capacity));
        _capacity = capacity;
        _extrapolationTicks = extrapolationTicks;
        _frames = new List<TimedSnapshot<T>>(capacity);
    }

    public double RenderTick { get; private set; }

    public void Reset(ulong tick, T state)
    {
        ValidateTick(tick);
        _frames.Clear();
        _frames.Add(new(tick, state));
        RenderTick = tick;
    }

    public bool Insert(ulong tick, T state)
    {
        if (_frames.Count == 0)
        {
            Reset(tick, state);
            return true;
        }
        ValidateTick(tick);
        var index = LowerBound(tick);
        if (index < _frames.Count && _frames[index].Tick == tick)
            return false;
        if (_frames.Count == _capacity)
        {
            if (index == 0)
                return false;
            _frames.RemoveAt(0);
            index--;
        }
        _frames.Insert(index, new(tick, state));
        RenderTick = Math.Max(RenderTick, _frames[0].Tick);
        return true;
    }

    public void Advance(double tick)
    {
        if (!double.IsFinite(tick))
            throw new ArgumentOutOfRangeException(nameof(tick));
        if (_frames.Count != 0)
            RenderTick = Math.Max(RenderTick, Math.Clamp(tick, _frames[0].Tick, (double)_frames[^1].Tick + _extrapolationTicks));
    }

    public bool TrySample(out SnapshotSample<T> sample)
    {
        if (_frames.Count == 0)
        {
            sample = default;
            return false;
        }
        var next = LowerBound(RenderTick);
        if (next == 0 || next < _frames.Count && _frames[next].Tick == RenderTick)
        {
            var exact = _frames[next];
            sample = new(exact, exact, 0);
            return true;
        }
        if (next < _frames.Count)
        {
            var from = _frames[next - 1];
            var to = _frames[next];
            sample = new(from, to, (RenderTick - from.Tick) / (to.Tick - from.Tick));
            return true;
        }

        var latest = _frames[^1];
        if (_frames.Count == 1 || _extrapolationTicks == 0)
            sample = new(latest, latest, 0);
        else
        {
            var previous = _frames[^2];
            var lead = Math.Min(RenderTick - latest.Tick, _extrapolationTicks);
            sample = new(previous, latest, 1 + lead / (latest.Tick - previous.Tick));
        }
        return true;
    }

    private static void ValidateTick(ulong tick)
    {
        if (tick >= 1UL << 52)
            throw new ArgumentOutOfRangeException(nameof(tick));
    }

    private int LowerBound(double tick)
    {
        var lo = 0;
        var hi = _frames.Count;
        while (lo < hi)
        {
            var mid = (lo + hi) / 2;
            if (_frames[mid].Tick < tick)
                lo = mid + 1;
            else
                hi = mid;
        }
        return lo;
    }
}
