using System.Diagnostics;
using Astra.Network.Wire;

namespace Astra.Network;

public enum ActionTraceStage { Queued, TransportAccepted, Receipt }

/// <summary>The room instance and current authority for an action trace.</summary>
public readonly record struct ActionTraceRoom(string Room, ulong Epoch, string AuthorityGeneration);

/// <summary>One client-clock observation of a reliable action, without the action or receipt payload.</summary>
/// <remarks>Timestamp uses <see cref="Stopwatch.GetTimestamp"/>. Tick on a receipt comes from the authority.</remarks>
public readonly record struct ActionTracePoint(ActionTraceRoom Room, uint Actor, ulong Sequence, uint Kind,
    ActionTraceStage Stage, long Timestamp, ulong IssuedTick, ulong Tick, ResultCode? Code);

public sealed partial class GameClient
{
    public ActionTraceRoom TraceRoom => new(_room, _epoch, _authorityGeneration);

    /// <summary>Opt in to action timing on the client loop. Keep subscribers fast and non-blocking.</summary>
    public event System.Action<ActionTracePoint>? ActionTraced;

    private void TraceAction(ActionTraceStage stage, PendingAction action, ulong tick, ResultCode? code = null) =>
        ActionTraced?.Invoke(new(TraceRoom, SeatActorId, action.Sequence, action.Kind, stage,
            Stopwatch.GetTimestamp(), action.IssuedTick, tick, code));
}
