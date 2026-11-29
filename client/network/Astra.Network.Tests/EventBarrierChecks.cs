using Astra.Network;
using Astra.Network.Wire;
using Google.Protobuf;

internal static class EventBarrierChecks
{
    private const int MaxFrameEvents = 2_048;

    internal static void Run()
    {
        CommitBeforeDelivery();
        BaselineAndReconnect();
        UnreliableDelivery();
        LargeFramesKeepTheirOriginalIndices();
        RejectMalformedAndOverloadedBatches();
        PredictionOutputsFollowAuthority();
        RollbackDoesNotStartUnseenOutputs();
        PredictionOriginsValidateBeforeDelivery();
        Console.WriteLine("Record-dependent event barriers, independent delivery lanes, reset and queue bounds passed.");
    }

    private static void CommitBeforeDelivery()
    {
        var records = new RoomRecordReplica();
        records.BeginBaseline(new Welcome { Baseline = new Snapshot { Tick = 7 }, Records = { Value("old") } });
        var stream = new RoomEventStream();
        stream.Reset(7);
        var gated = Batch(9, 10, 1, 4);
        Require(stream.Receive(gated, records), "The gated batch was ignored.");
        Require(!stream.Receive(gated, records), "The gated batch was queued twice.");
        Require(stream.Delivered.IsEmpty, "The effect was exposed before the first part.");

        var first = Part(10, 0, true, "a");
        first.Removed.Add(new RecordKey { Collection = "devices", Id = "old" });
        Require(records.Apply(first) is null, "The first part committed an incomplete view.");
        stream.Release(records);
        Require(stream.Delivered.IsEmpty && records.Records.ContainsKey(new("devices", "old")),
            "A partial view or its effect escaped.");

        Require(stream.Receive(Batch(9, null, 0), records) && stream.Receive(Batch(12, null, 3), records),
            "The gated lane blocked immediate effects.");
        Require(!stream.Receive(Batch(12, null, 3), records) && !stream.Receive(Batch(11, null, 2), records),
            "The immediate lane accepted a replay.");
        Require(Identities(stream).SequenceEqual([(9UL, 0), (12UL, 3)]), "Immediate effect identities changed.");

        Require(records.Apply(Part(10, 1, false, "b")) is { Tick: 10 } && records.Records.Count == 2,
            "The record transaction did not finish.");
        stream.Release(records);
        stream.Release(records);
        Require(Identities(stream).SequenceEqual([(9UL, 0), (12UL, 3), (9UL, 1), (9UL, 4)]),
            "Delayed effects lost their original identity or were repeated after the commit.");

        stream.ClearDelivered();
        Require(stream.Receive(Batch(11, 10, 2), records) && Identities(stream).SequenceEqual([(11UL, 2)]),
            "A no-change fence did not reuse the committed record tick behind the source tick.");
        Require(stream.Receive(Batch(13, 14, 0), records), "The later gate was ignored.");
        Require(records.Apply(Part(16, 0, false, "c")) is { Tick: 16 }, "A superseding view did not commit.");
        stream.Release(records);
        Require(Identities(stream).SequenceEqual([(11UL, 2), (13UL, 0)]),
            "A superseding committed view did not resolve the older gate.");
    }

    private static void BaselineAndReconnect()
    {
        var records = new RoomRecordReplica();
        var stream = new RoomEventStream();
        records.BeginBaseline(new Welcome { Baseline = new Snapshot { Tick = 20 }, RecordBaselinePending = true });
        stream.Reset(20);
        Require(stream.Receive(Batch(22, 20, 0), records) && stream.Delivered.IsEmpty,
            "An incomplete new baseline authorized a dependent event.");
        Require(records.Apply(Part(20, 0, false, "baseline")) is { Baseline: true }, "The deferred baseline did not commit.");
        stream.Release(records);
        Require(Identities(stream).SequenceEqual([(22UL, 0)]), "Completing the baseline did not release its event.");

        Require(stream.Receive(Batch(23, 24, 0), records), "The pending event was ignored.");
        records.BeginBaseline(new Welcome { Baseline = new Snapshot { Tick = 25 } });
        stream.Reset(25);
        stream.Release(records);
        Require(stream.Delivered.IsEmpty && !stream.Receive(Batch(23, 24, 0), records) &&
            !stream.Receive(Batch(25, null, 0), records), "The resumed connection exposed a historical event.");
        Require(stream.Receive(Batch(26, 25, 0), records) && Identities(stream).SequenceEqual([(26UL, 0)]),
            "The newly committed connection did not expose its own event.");
    }

    private static void UnreliableDelivery()
    {
        var records = new RoomRecordReplica();
        records.BeginBaseline(new Welcome { Baseline = new Snapshot { Tick = 7 } });
        var stream = new RoomEventStream();
        stream.Reset(7);
        Require(!stream.Receive(Batch(7, null, 0), records, unreliable: true),
            "The unreliable lane accepted an effect from before joining.");
        Reject(() => stream.Receive(Batch(12, 8, 0), records, unreliable: true));
        Require(stream.Receive(Batch(11, null, 3), records, unreliable: true),
            "A malformed unreliable batch modified the delivery frontier.");
        Require(!stream.Receive(Batch(11, null, 3), records, unreliable: true) &&
            !stream.Receive(Batch(10, null, 3), records, unreliable: true),
            "The unreliable lane delivered a duplicate or an older batch.");
        Require(stream.Receive(Batch(10, null, 0), records) && stream.Receive(Batch(11, null, 1), records) &&
            stream.Receive(Batch(11, 12, 2), records),
            "An unreliable batch suppressed older or same-tick reliable events.");
        Require(Identities(stream).SequenceEqual([(11UL, 3), (10UL, 0), (11UL, 1)]),
            "Independent lanes changed effect identities or released an effect before its commit.");
        Require(records.Apply(Part(12, 0, false, "committed")) is { Tick: 12 }, "The record view did not commit.");
        stream.Release(records);
        Require(stream.Delivered.ToArray().Select(notice => (notice.Tick, notice.Index, notice.Unreliable))
            .SequenceEqual([(11UL, 3, true), (10UL, 0, false), (11UL, 1, false), (11UL, 2, false)]),
            "Delivery metadata, event identity or fence order changed.");

        stream.Reset(20);
        Require(stream.Delivered.IsEmpty && !stream.Receive(Batch(19, null, 0), records, unreliable: true) &&
            stream.Receive(Batch(21, null, 0), records, unreliable: true),
            "The resumed connection did not use the welcome tick as the new delivery frontier.");
        stream.Reset();
        Require(stream.Receive(Batch(1, null, 0), records, unreliable: true),
            "A previous room's delivery frontier suppressed a new room's effect.");
    }

    private static void RejectMalformedAndOverloadedBatches()
    {
        var records = new RoomRecordReplica();
        var stream = new RoomEventStream();
        stream.Reset(7);
        Reject(() => stream.Receive(Batch(8, null), records));
        Reject(() => stream.Receive(Batch(8, null, Enumerable.Range(0, MaxFrameEvents + 1).Select(i => (uint)i).ToArray()), records));
        Reject(() => stream.Receive(Batch(8, null, MaxFrameEvents), records));
        Reject(() => stream.Receive(Batch(8, null, 2, 2), records));
        Reject(() => stream.Receive(Batch(8, null, 2, 1), records));
        Reject(() => stream.Receive(Batch(1UL << 52, null, 0), records));
        Reject(() => stream.Receive(Batch(8, 6, 0), records));
        Reject(() => stream.Receive(Batch(8, 1UL << 52, 0), records));
        var item = Batch(8, null, 0);
        item.Items[0].Kind = 0;
        Reject(() => stream.Receive(item, records));
        item.Items[0].Kind = 1;
        item.Items[0].Payload = ByteString.CopyFrom(new byte[513]);
        Reject(() => stream.Receive(item, records));
        Require(stream.Receive(Batch(8, 10, 0), records), "Malformed batches modified the lane frontier.");
        Reject(() => stream.Receive(Batch(9, 9, 0), records));

        stream.Reset();
        for (ulong tick = 1; tick <= 256; tick++)
            Require(stream.Receive(Batch(tick, 300, 0), records), "A bounded queue rejected an allowed batch.");
        Reject(() => stream.Receive(Batch(257, 300, 0), records));
        Require(stream.Receive(Batch(260, null, 0), records) && Identities(stream).SequenceEqual([(260UL, 0)]),
            "The gated queue limit stopped the independent lane.");

        stream.Reset();
        var large = Batch(1, 50, Enumerable.Range(0, 64).Select(i => (uint)i).ToArray());
        var payload = ByteString.CopyFrom(new byte[512]);
        foreach (var entry in large.Items)
            entry.Payload = payload;
        var pendingBytes = 0;
        for (ulong tick = 1; ; tick++)
        {
            var batch = large.Clone();
            batch.Tick = tick;
            pendingBytes += batch.CalculateSize();
            if (pendingBytes > 1 << 20)
            {
                Reject(() => stream.Receive(batch, records));
                break;
            }
            Require(stream.Receive(batch, records), "A batch below the byte budget was rejected.");
        }
    }

    private static void LargeFramesKeepTheirOriginalIndices()
    {
        var records = new RoomRecordReplica();
        records.BeginBaseline(new Welcome { Baseline = new Snapshot { Tick = 1 } });
        var stream = new RoomEventStream();
        stream.Reset(1);
        const int lastIndex = MaxFrameEvents - 1;
        var full = Batch(2, null, Enumerable.Range(0, MaxFrameEvents).Select(i => (uint)i).ToArray());
        Require(stream.Receive(full, records) && stream.Delivered.Length == MaxFrameEvents && stream.Delivered[^1].Index == lastIndex,
            "A valid large event batch lost its highest index.");

        stream.ClearDelivered();
        Require(stream.Receive(Batch(3, null, 63, 128), records) &&
            stream.Receive(Batch(3, null, 64, 1_024), records, unreliable: true) &&
            stream.Receive(Batch(3, 4, 65, lastIndex), records), "Event projections changed lanes at a high frame index.");
        Require(records.Apply(Part(4, 0, false, "committed")) is { Tick: 4 }, "The record view did not commit.");
        stream.Release(records);
        Require(Identities(stream).SequenceEqual([(3UL, 63), (3UL, 128), (3UL, 64), (3UL, 1_024), (3UL, 65), (3UL, lastIndex)]),
            "Projected or deferred events lost their original identities.");
    }

    private static (ulong Tick, int Index)[] Identities(RoomEventStream stream) =>
        stream.Delivered.ToArray().Select(notice => (notice.Tick, notice.Index)).ToArray();

    private static void PredictionOutputsFollowAuthority()
    {
        var outputs = new PredictionOutputs(8);
        outputs.Begin(3, 5);
        var action = new Astra.Network.PredictionOrigin(5, PredictionStream.Action, 1, 0);
        var step = action with { Stream = PredictionStream.Step };
        var anotherAction = action with { Ordinal = 1 };
        var otherSeat = action with { ActorId = 6 };
        Require(outputs.TrySpawn(action, true, out var first) && outputs.TryEffect(action, true), "The first local predictions did not start.");
        Require(!outputs.TrySpawn(action, true, out var duplicate) && duplicate == first && !outputs.TryEffect(action, true),
            "Revisiting the same input ordinal spawned a second visual or effect.");
        Require(outputs.TrySpawn(step, true, out var stepHandle) && stepHandle != first && outputs.TryEffect(step, true),
            "The same sequence in another input stream collided.");
        Require(outputs.TrySpawn(anotherAction, true, out var second) && second != first && outputs.TryEffect(anotherAction, true),
            "Another output ordinal collided with the first one.");
        Drain(outputs);

        var authoritative = new ActorState { Id = 20, Origin = action };
        outputs.ObserveActors([new ActorState { Id = 21, Origin = otherSeat }, authoritative], 2);
        outputs.ObserveReceipt(1, ResultCode.Applied);
        Require(outputs.TryGetSpawn(20, out var matched) && matched == first && !outputs.TryGetSpawn(21, out _) &&
            Drain(outputs).SequenceEqual([new PredictionOutputs.Change(action, PredictionOutputStatus.Confirmed, first, 20)]),
            "An applied receipt replaced a real match, confirmed a missing output, or matched another seat.");
        outputs.ObserveEffects([new WorldNotice { Tick = 3, Origin = action }, new WorldNotice { Tick = 3, Origin = otherSeat },
            new WorldNotice { Tick = 4, Origin = otherSeat }]);
        Require(outputs.Presentation.Length == 1 && outputs.Presentation[0].Origin == otherSeat &&
            Drain(outputs).SequenceEqual([new PredictionOutputs.Change(action, PredictionOutputStatus.Confirmed)]),
            "An exact local match replayed the effect or suppressed a different seat's first appearance.");
        outputs.ClearPresentation();
        var authorityFirst = action with { Sequence = 2 };
        outputs.ObserveEffects([new WorldNotice { Tick = 5, Origin = authorityFirst }]);
        Require(outputs.Presentation.Length == 1 && !outputs.TryEffect(authorityFirst, true),
            "Authority arriving before local registration played the effect twice.");

        outputs.ObserveReceipt(1, ResultCode.AlreadyProcessed);
        Require(Drain(outputs).SequenceEqual([new PredictionOutputs.Change(anotherAction, PredictionOutputStatus.Uncertain, second),
            new PredictionOutputs.Change(anotherAction, PredictionOutputStatus.Uncertain)]),
            "An already-processed receipt changed a confirmed output or the other input stream.");
        outputs.Begin(3, 5); // Resume this seat using its new authoritative baseline.
        outputs.ObserveActors([authoritative, new ActorState { Id = 22, Origin = anotherAction }], 6);
        outputs.ObserveEffects([new WorldNotice { Tick = 7, Origin = anotherAction }]);
        Require(outputs.TryGetSpawn(20, out matched) && matched == first && outputs.TryGetSpawn(22, out matched) && matched == second &&
            Drain(outputs).SequenceEqual([new PredictionOutputs.Change(anotherAction, PredictionOutputStatus.Confirmed, second, 22),
                new PredictionOutputs.Change(anotherAction, PredictionOutputStatus.Confirmed)]),
            "Same-seat resume discarded valid handles or blocked definitive confirmation after an uncertain receipt.");
        outputs.ObserveActors([authoritative], 7);
        Require(!outputs.TryGetSpawn(22, out _) && Drain(outputs).SequenceEqual([new PredictionOutputs.Change(anotherAction,
            PredictionOutputStatus.Removed, second, 22)]), "A complete view did not remove the disappeared predicted entity.");

        var rejected = action with { Sequence = 3 };
        Require(outputs.TrySpawn(rejected, true, out var rejectedHandle) && outputs.TryEffect(rejected, true), "Could not predict a rejected action.");
        Drain(outputs);
        outputs.ObserveReceipt(3, ResultCode.Rejected);
        Require(Drain(outputs).SequenceEqual([new PredictionOutputs.Change(rejected, PredictionOutputStatus.Rejected, rejectedHandle),
            new PredictionOutputs.Change(rejected, PredictionOutputStatus.Rejected)]), "An explicit rejection failed to withdraw the pending outputs.");
        outputs.Advance(40, origin => origin == step);
        outputs.Advance(60, origin => origin == step);
        var expired = Drain(outputs);
        Require(expired.SequenceEqual([new PredictionOutputs.Change(step, PredictionOutputStatus.Expired, stepHandle),
            new PredictionOutputs.Change(step, PredictionOutputStatus.Expired)]) && !outputs.TrySpawn(step, true, out _) &&
            !outputs.TryEffect(step, true), "Expiry replayed an unresolved input or failed to withdraw it exactly once.");
        var abandoned = action with { Sequence = 4 };
        Require(outputs.TrySpawn(abandoned, true, out var abandonedHandle) && outputs.TryEffect(abandoned, true),
            "Could not create an uncertain prediction before leaving the room.");
        outputs.ObserveReceipt(4, ResultCode.AlreadyProcessed);
        outputs.Begin(4, 5);
        var removed = Drain(outputs);
        Require(removed.Length == 3 &&
            removed.Contains(new PredictionOutputs.Change(abandoned, PredictionOutputStatus.Removed, abandonedHandle)) &&
            removed.Contains(new PredictionOutputs.Change(abandoned, PredictionOutputStatus.Removed)),
            "Leaving a room did not retire an uncertain visual or exposed queued changes from the previous room.");
        Require(!outputs.TryGetSpawn(20, out _) && outputs.TrySpawn(action, true, out var newHandle) && newHandle > first &&
            outputs.TryEffect(action, true), "A new room epoch inherited an old handle or duplicate filter.");
    }

    private static void RollbackDoesNotStartUnseenOutputs()
    {
        var outputs = new PredictionOutputs(8);
        outputs.Begin(3, 5);
        var origin = new Astra.Network.PredictionOrigin(5, PredictionStream.Step, 1, 0);
        var created = new List<bool>();
        var model = new RollbackBuffer<int, int>(8, (state, input, tick) =>
        {
            var output = origin with { Ordinal = (uint)state };
            created.Add(outputs.TrySpawn(output, !RollbackReplay.Active, out _));
            created.Add(outputs.TryEffect(output, !RollbackReplay.Active));
            return state + input;
        });
        model.Reset(10, 0);
        model.Step(2);
        model.Step(3);
        Require(model.Reconcile(11, 9) is { Outcome: RollbackOutcome.Replayed, ReplayedTicks: 1 } && model.State == 12 &&
            created.SequenceEqual([true, true, true, true, false, false]) && !RollbackReplay.Active,
            "Replaying a corrected input spawned a newly reached ordinal or left the side-effect guard active.");
        model.Step(4);
        Require(created[^1] && created[^2], "An ordinary live step remained guarded after replay.");
    }

    private static void PredictionOriginsValidateBeforeDelivery()
    {
        var records = new RoomRecordReplica();
        var stream = new RoomEventStream();
        var batch = Batch(1, null, 0, 1);
        var origin = new Astra.Network.Wire.PredictionOrigin { ActorId = 5, Stream = InputOriginStream.Action, Sequence = 1 };
        batch.Items[0].PredictionOrigin = origin;
        batch.Items[1].PredictionOrigin = origin.Clone();
        Reject(() => stream.Receive(batch, records));
        batch.Items[1].PredictionOrigin.Ordinal = 1;
        batch.Items[1].PredictionOrigin.Sequence = 0;
        Reject(() => stream.Receive(batch, records));
        batch.Items[1].PredictionOrigin.Sequence = 1;
        Require(stream.Receive(batch, records) && stream.Delivered[1].Origin is { ActorId: 5, Sequence: 1, Ordinal: 1 },
            "Rejecting an invalid origin changed the delivery frontier or the accepted provenance.");
        var snapshot = new Snapshot { Tick = 1, Actors = { new Actor { Id = 1, PredictionOrigin = origin },
            new Actor { Id = 2, PredictionOrigin = origin.Clone() } } };
        Reject(() => SnapshotFrame.FromWire(snapshot));
        snapshot.Actors[1].PredictionOrigin.Ordinal = 2;
        var actors = SnapshotFrame.FromWire(snapshot).Actors;
        Require(actors[0].Origin is { Ordinal: 0 } && !actors[0].ContinuousWith(actors[0] with { Origin = actors[1].Origin }),
            "A newly reused actor identity was interpolated across its previous origin.");
    }

    private static PredictionOutputs.Change[] Drain(PredictionOutputs outputs)
    {
        var changes = new List<PredictionOutputs.Change>();
        while (outputs.TryDequeue(out var change))
            changes.Add(change);
        return changes.ToArray();
    }

    private static Events Batch(ulong source, ulong? required, params uint[] indices)
    {
        var batch = new Events { Epoch = 1, Tick = source };
        if (required.HasValue)
            batch.AfterRecordsTick = required.Value;
        foreach (var index in indices)
            batch.Items.Add(new WorldEvent { Kind = 1, Index = index });
        return batch;
    }

    private static RecordPatch Part(ulong tick, uint index, bool more, string id) => new()
    {
        Epoch = 1, Tick = tick, PartIndex = index, MoreParts = more, Upserts = { Value(id) },
    };

    private static StateRecord Value(string id) => new()
    {
        Key = new RecordKey { Collection = "devices", Id = id }, Data = ByteString.CopyFromUtf8(id),
    };

    private static void Reject(System.Action receive)
    {
        try { receive(); }
        catch (InvalidDataException) { return; }
        throw new InvalidOperationException("A malformed or oversized world event batch was accepted.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
