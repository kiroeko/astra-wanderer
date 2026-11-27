namespace Astra.Network;

internal sealed class RemoteTimeline(int capacity, uint extrapolationTicks)
{
    private readonly List<SnapshotFrame> _frames = new(capacity);
    internal double RenderTick { get; private set; }

    internal void Reset(SnapshotFrame initial)
    {
        _frames.Clear();
        _frames.Add(initial);
        RenderTick = initial.Tick;
    }

    internal bool Insert(SnapshotFrame frame)
    {
        var index = LowerBound(frame.Tick);
        if (index < _frames.Count && _frames[index].Tick == frame.Tick)
            return false;
        if (index == 0 && _frames.Count == capacity)
            return false;
        if (_frames.Count == capacity)
        {
            _frames.RemoveAt(0);
            index--;
        }
        _frames.Insert(index, frame);
        return true;
    }

    internal void Advance(double tick)
    {
        RenderTick = Math.Max(RenderTick, Math.Clamp(tick, _frames[0].Tick, _frames[^1].Tick + extrapolationTicks));
    }

    internal bool TrySample(uint id, out RenderActor actor)
    {
        actor = default;
        var next = LowerBound(RenderTick);
        if (next < _frames.Count && _frames[next].Tick == RenderTick &&
            _frames[next].TryActor(id, out var exact))
        {
            actor = At(exact);
            return true;
        }
        if (next == 0 || next < _frames.Count && _frames[next].Tick == RenderTick)
            return false;
        var earlier = _frames[next - 1];
        if (!earlier.TryActor(id, out var from))
            return false;
        actor = At(from);
        if (next < _frames.Count)
        {
            var later = _frames[next];
            if (later.TryActor(id, out var to) && from.ContinuousWith(to))
                actor = Between(from, to, (RenderTick - earlier.Tick) / (later.Tick - earlier.Tick), from);
        }
        else if (next >= 2 && extrapolationTicks != 0)
        {
            var previous = _frames[next - 2];
            if (previous.TryActor(id, out var to) && from.ContinuousWith(to))
            {
                var lead = Math.Min(RenderTick - earlier.Tick, extrapolationTicks);
                actor = Between(to, from, 1 + lead / (earlier.Tick - previous.Tick), from);
            }
        }
        return true;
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

    private static RenderActor At(ActorState state) => new(state, state.Position.X, state.Position.Z);

    private static RenderActor Between(ActorState from, ActorState to, double fraction, ActorState state) =>
        new(state,
            from.Position.X + ((double)to.Position.X - from.Position.X) * fraction,
            from.Position.Z + ((double)to.Position.Z - from.Position.Z) * fraction);
}
