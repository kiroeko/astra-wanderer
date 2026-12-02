namespace Astra.Network;

internal sealed class RemoteTimeline(int capacity, uint extrapolationTicks)
{
    private readonly SnapshotTimeline<SnapshotFrame> _timeline = new(capacity, extrapolationTicks);

    internal double RenderTick => _timeline.RenderTick;
    internal void Reset(SnapshotFrame initial) => _timeline.Reset(initial.Tick, initial);
    internal void Insert(SnapshotFrame frame) => _timeline.Insert(frame.Tick, frame);
    internal void Advance(double tick) => _timeline.Advance(tick);

    internal Wire.RenderView CaptureView(SnapshotFrame latest, uint controlledActorId, uint targetActorId = 0)
    {
        // A newly controlled body or a newly visible target may be missing
        // from the delayed view. Use one valid snapshot for both participants.
        if (NeedsCurrentFrame(latest, controlledActorId) ||
            targetActorId != 0 && NeedsCurrentFrame(latest, targetActorId))
            return new Wire.RenderView { FromTick = latest.Tick, ToTick = latest.Tick };
        return CaptureView();
    }

    private bool NeedsCurrentFrame(SnapshotFrame latest, uint actorId) =>
        latest.TryActor(actorId, out var current) &&
        (!TrySample(actorId, out var earlier) || earlier.State.MotionRevision != current.MotionRevision);

    internal Wire.RenderView CaptureView()
    {
        if (!_timeline.TrySample(out var sample))
            throw new InvalidOperationException("No authoritative view to stamp.");
        if (sample.Extrapolated)
            return new Wire.RenderView { FromTick = sample.From.Tick, ToTick = sample.To.Tick,
                ExtrapolationFraction = (uint)Math.Max(1, Math.Round((RenderTick - sample.To.Tick) * 65_536)) };
        if (sample.From.Tick == sample.To.Tick)
            return new Wire.RenderView { FromTick = sample.To.Tick, ToTick = sample.To.Tick };
        return new Wire.RenderView
        {
            FromTick = sample.From.Tick, ToTick = sample.To.Tick,
            Fraction = (uint)Math.Clamp(Math.Round(sample.Fraction * 65_536), 1, 65_535),
        };
    }

    internal bool TrySample(uint id, out RenderActor actor)
    {
        actor = default;
        if (!_timeline.TrySample(out var sample))
            return false;
        var frame = sample.Extrapolated ? sample.To.State : sample.From.State;
        if (!frame.TryActor(id, out var state))
            return false;

        actor = new(state, state.Position.X, state.Position.Z);
        if (sample.From.Tick != sample.To.Tick)
        {
            var other = sample.Extrapolated ? sample.From.State : sample.To.State;
            if (other.TryActor(id, out var adjacent) && state.ContinuousWith(adjacent))
                actor = sample.Extrapolated
                    ? Between(adjacent, state, sample.Fraction, state)
                    : Between(state, adjacent, sample.Fraction, state);
        }
        return true;
    }

    private static RenderActor Between(ActorState from, ActorState to, double fraction, ActorState state) =>
        new(state,
            from.Position.X + ((double)to.Position.X - from.Position.X) * fraction,
            from.Position.Z + ((double)to.Position.Z - from.Position.Z) * fraction)
        {
            Y = from.Position.Y + ((double)to.Position.Y - from.Position.Y) * fraction,
        };
}
