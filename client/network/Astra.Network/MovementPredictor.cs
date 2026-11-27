namespace Astra.Network;

internal sealed class MovementPredictor(ClientOptions options, Func<ActorState, MoveDirection, Position> stepMove)
{
    private readonly InputSample[] _inputs = new InputSample[options.PredictionHistoryTicks];
    private ActorState _state;
    private double _offsetX;
    private double _offsetZ;

    internal ulong Tick { get; private set; }
    internal ulong CorrectionCount { get; private set; }
    internal ulong ReplayedTicks { get; private set; }
    internal RenderActor Render => new(_state, _state.Position.X + _offsetX, _state.Position.Z + _offsetZ);

    internal void Reset(ulong tick, ActorState state)
    {
        Tick = tick;
        _state = state;
        _offsetX = _offsetZ = 0;
        Array.Clear(_inputs);
    }

    internal void Step(MoveDirection input)
    {
        Tick++;
        _inputs[Tick % (ulong)_inputs.Length] = new(Tick, input);
        Apply(input);
    }

    private void Apply(MoveDirection input)
    {
        _state = _state with { Position = stepMove(_state, input) };
    }

    internal void Reconcile(ulong tick, ActorState state)
    {
        var before = Render;
        var end = Tick;
        if (!_state.ContinuousWith(state) || end > tick && end - tick > (ulong)_inputs.Length)
        {
            CorrectionCount++;
            Reset(tick, state);
            return;
        }
        Tick = tick;
        _state = state;
        while (Tick < end)
        {
            var sample = _inputs[(Tick + 1) % (ulong)_inputs.Length];
            if (sample.Tick != Tick + 1)
            {
                CorrectionCount++;
                Reset(tick, state);
                return;
            }
            Apply(sample.Input);
            Tick++;
            ReplayedTicks++;
        }
        var dx = before.X - _state.Position.X;
        var dz = before.Z - _state.Position.Z;
        if (before.State.Position != _state.Position)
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

    private readonly record struct InputSample(ulong Tick, MoveDirection Input);
}
