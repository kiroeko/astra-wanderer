using Astra.Network;
using Astra.Network.Wire;
using Google.Protobuf;

internal static class EventBarrierChecks
{
    internal static void Run()
    {
        CommitBeforeDelivery();
        BaselineAndReconnect();
        UnreliableDelivery();
        RejectMalformedAndOverloadedBatches();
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
        Reject(() => stream.Receive(Batch(8, null, Enumerable.Range(0, 65).Select(i => (uint)i).ToArray()), records));
        Reject(() => stream.Receive(Batch(8, null, 64), records));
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

    private static (ulong Tick, int Index)[] Identities(RoomEventStream stream) =>
        stream.Delivered.ToArray().Select(notice => (notice.Tick, notice.Index)).ToArray();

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
