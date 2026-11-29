namespace Astra.Network;

public sealed partial class GameClient
{
    private SequenceHistory<RetainedAction>? _actionHistory;

    private void RecordActionForRecovery(PendingAction action)
    {
        if (_resolveReconnect is not null)
            (_actionHistory ??= new(256)).Record(action.Sequence, new(action.Kind, action.IssuedTick, action.Packet));
    }

    private void ReplayActions(ulong checkpointSequence, uint maxLeadTicks)
    {
        if (checkpointSequence >= _actionSequence)
            return;
        if (_actionHistory is not { } history || _actionSequence - checkpointSequence > (ulong)history.Capacity)
            throw new InvalidDataException("The restored authority exceeds the retained action window.");

        var pendingBySequence = _pending.ToDictionary(action => action.Sequence);
        var replay = _pending.Where(action => action.Sequence <= checkpointSequence && !action.Historical).ToList();
        foreach (var action in replay)
            action.WaitForTick = 0;
        for (var sequence = checkpointSequence; sequence < _actionSequence;)
        {
            ++sequence;
            if (!pendingBySequence.TryGetValue(sequence, out var action))
            {
                if (!history.TryGet(sequence, out var original))
                    throw new InvalidDataException("The restored authority requires an unavailable action.");
                action = new PendingAction(sequence, original.Kind, original.IssuedTick, original.Packet) { Historical = true };
            }
            action.WaitForTick = action.IssuedTick > maxLeadTicks ? action.IssuedTick - maxLeadTicks : 0;
            replay.Add(action);
        }
        _pending.Clear();
        _pending.AddRange(replay);
    }

    private readonly record struct RetainedAction(uint Kind, ulong IssuedTick, byte[] Packet);
}
