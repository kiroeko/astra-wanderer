namespace Astra.Network;

public enum RollbackOutcome { Ignored, Applied, Replayed, Resynchronized }
public readonly record struct RollbackResult(RollbackOutcome Outcome, ulong ReplayedTicks);

internal static class RollbackReplay
{
    // A nested replay restores its caller's state, even across buffer types.
    [ThreadStatic]
    internal static bool Active;
}

/// <summary>Reconciles an arbitrary deterministic simulation with authority on the room tick timeline.</summary>
/// <remarks>Inputs and states are immutable values. The step must return state without producing external effects.</remarks>
public sealed class RollbackBuffer<TState, TInput>
{
    private readonly Sample[] _inputs;
    private readonly Func<TState, TInput, ulong, TState> _step;
    private bool _initialized;

    public RollbackBuffer(int historyTicks, Func<TState, TInput, ulong, TState> step)
    {
        if (historyTicks is < 1 or > 16_384)
            throw new ArgumentOutOfRangeException(nameof(historyTicks));
        ArgumentNullException.ThrowIfNull(step);
        _inputs = new Sample[historyTicks];
        _step = step;
    }

    public TState State { get; private set; } = default!;
    public ulong Tick { get; private set; }
    public ulong AuthoritativeTick { get; private set; }

    public void Reset(ulong tick, TState authoritative)
    {
        _initialized = true;
        Tick = AuthoritativeTick = tick;
        State = authoritative;
        Array.Clear(_inputs);
    }

    public void Step(TInput input)
    {
        if (!_initialized)
            throw new InvalidOperationException("A rollback timeline needs an authoritative baseline.");
        var tick = checked(Tick + 1);
        State = _step(State, input, tick);
        _inputs[tick % (ulong)_inputs.Length] = new Sample(tick, input);
        Tick = tick;
    }

    public RollbackResult Reconcile(ulong tick, TState authoritative, bool discontinuity = false)
    {
        if (_initialized && (tick < AuthoritativeTick || tick == AuthoritativeTick && !discontinuity))
            return new(RollbackOutcome.Ignored, 0);
        if (!_initialized || discontinuity || Tick > tick && Tick - tick > (ulong)_inputs.Length)
        {
            Reset(tick, authoritative);
            return new(RollbackOutcome.Resynchronized, 0);
        }

        var state = authoritative;
        var end = Math.Max(Tick, tick);
        var wasReplaying = RollbackReplay.Active;
        try
        {
            RollbackReplay.Active = true;
            for (var replayed = tick; replayed < end;)
            {
                var next = ++replayed;
                var sample = _inputs[next % (ulong)_inputs.Length];
                if (sample.Tick != next)
                {
                    Reset(tick, authoritative);
                    return new(RollbackOutcome.Resynchronized, 0);
                }
                state = _step(state, sample.Input, next);
            }
        }
        finally { RollbackReplay.Active = wasReplaying; }
        State = state;
        Tick = end;
        AuthoritativeTick = tick;
        return new(end == tick ? RollbackOutcome.Applied : RollbackOutcome.Replayed, end - tick);
    }

    private readonly record struct Sample(ulong Tick, TInput Input);
}
