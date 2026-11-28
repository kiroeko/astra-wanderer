namespace Astra.Network;

internal sealed class MovementPredictor(ClientOptions options, Func<ActorState, MoveDirection, Position> stepMove)
{
    private readonly RollbackBuffer<ActorState, MoveDirection> _simulation = new(options.PredictionHistoryTicks,
        (state, input, _) => state with { Position = stepMove(state, input) });
    private double _offsetX;
    private double _offsetZ;

    internal ulong Tick => _simulation.Tick;
    internal ulong CorrectionCount { get; private set; }
    internal ulong ReplayedTicks { get; private set; }
    internal RenderActor Render => new(_simulation.State, _simulation.State.Position.X + _offsetX, _simulation.State.Position.Z + _offsetZ);

    internal void Reset(ulong tick, ActorState state)
    {
        _simulation.Reset(tick, state);
        _offsetX = _offsetZ = 0;
    }

    internal void Step(MoveDirection input) => _simulation.Step(input);

    internal void Reconcile(ulong tick, ActorState state)
    {
        var before = Render;
        var result = _simulation.Reconcile(tick, state, !before.State.ContinuousWith(state));
        if (result.Outcome == RollbackOutcome.Ignored)
            return;
        if (result.Outcome == RollbackOutcome.Resynchronized)
        {
            CorrectionCount++;
            _offsetX = _offsetZ = 0;
            return;
        }
        ReplayedTicks += result.ReplayedTicks;
        var position = _simulation.State.Position;
        var dx = before.X - position.X;
        var dz = before.Z - position.Z;
        if (before.State.Position != position)
            CorrectionCount++;
        if (dx * dx + dz * dz > options.SnapDistance * options.SnapDistance)
            dx = dz = 0;
        _offsetX = dx;
        _offsetZ = dz;
    }

    internal void Decay(double seconds)
    {
        var decay = Math.Pow(0.5, seconds / options.CorrectionHalfLife.TotalSeconds);
        _offsetX *= decay;
        _offsetZ *= decay;
    }
}
