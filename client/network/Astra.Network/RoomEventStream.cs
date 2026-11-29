using System.Runtime.InteropServices;
using Astra.Network.Wire;

namespace Astra.Network;

internal sealed class RoomEventStream
{
    private const int MaxItems = 2_048, MaxPayloadBytes = 512;
    private const int MaxPendingBatches = 256, MaxPendingBytes = 1 << 20;
    private readonly List<WorldNotice> _delivered = [];
    private readonly Queue<(Events Batch, int Bytes)> _pending = [];
    private ulong _immediateTick, _gatedTick, _unreliableTick, _requiredRecordsTick;
    private int _pendingBytes;

    internal ReadOnlySpan<WorldNotice> Delivered => CollectionsMarshal.AsSpan(_delivered);

    internal void ClearDelivered() => _delivered.Clear();

    internal void Reset(ulong baselineTick = 0)
    {
        _immediateTick = _gatedTick = _unreliableTick = _requiredRecordsTick = baselineTick;
        _pending.Clear();
        _pendingBytes = 0;
        ClearDelivered();
    }

    // Each delivery lane has its own source tick frontier.
    internal bool Receive(Events batch, RoomRecordReplica records, bool unreliable = false)
    {
        var gated = batch.HasAfterRecordsTick;
        if (unreliable)
        {
            if (gated)
                throw new InvalidDataException("Unreliable world events cannot declare a record barrier.");
            if (batch.Tick <= _unreliableTick)
                return false;
            Validate(batch);
            _unreliableTick = batch.Tick;
            Deliver(batch, unreliable: true);
            return true;
        }

        if (batch.Tick <= (gated ? _gatedTick : _immediateTick))
            return false;
        Validate(batch);

        if (!gated)
        {
            _immediateTick = batch.Tick;
            Deliver(batch);
            return true;
        }

        var required = batch.AfterRecordsTick;
        if (required < _requiredRecordsTick || required >= (1UL << 52))
            throw new InvalidDataException("Invalid world event record barrier.");

        if (records.Ready && records.Tick >= required)
            Deliver(batch);
        else
        {
            var bytes = batch.CalculateSize();
            if (_pending.Count >= MaxPendingBatches || bytes > MaxPendingBytes - _pendingBytes)
                throw new InvalidDataException("Pending world events exceed capacity.");
            _pending.Enqueue((batch, bytes));
            _pendingBytes += bytes;
        }
        _gatedTick = batch.Tick;
        _requiredRecordsTick = required;
        return true;
    }

    // Called after any committed record update is reported to state consumers.
    internal void Release(RoomRecordReplica records)
    {
        if (!records.Ready)
            return;
        while (_pending.TryPeek(out var pending) && pending.Batch.AfterRecordsTick <= records.Tick)
        {
            _pending.Dequeue();
            _pendingBytes -= pending.Bytes;
            Deliver(pending.Batch);
        }
    }

    private static void Validate(Events batch)
    {
        if (batch.Tick >= (1UL << 52) || batch.Items.Count is 0 or > MaxItems)
            throw new InvalidDataException("Invalid world event batch bounds.");
        var previous = -1;
        HashSet<PredictionOrigin>? origins = null;
        foreach (var item in batch.Items)
        {
            if (item.Kind == 0 || item.Index >= MaxItems || (int)item.Index <= previous || item.Payload.Length > MaxPayloadBytes)
                throw new InvalidDataException("Invalid world event index, kind or payload.");
            previous = (int)item.Index;
            if (PredictionOrigin.Read(item.PredictionOrigin) is { } source && !(origins ??= []).Add(source))
                throw new InvalidDataException("Duplicate room effect prediction origin.");
        }
    }

    private void Deliver(Events batch, bool unreliable = false)
    {
        foreach (var item in batch.Items)
            _delivered.Add(new WorldNotice(batch.Tick, (int)item.Index, item.Kind, item.Source, item.Target, item.Value,
                item.Payload.Memory) { Unreliable = unreliable, Origin = PredictionOrigin.Read(item.PredictionOrigin) });
    }
}
