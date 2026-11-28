using Astra.Network;
using Astra.Network.Wire;
using Google.Protobuf;

internal static class RecordAssemblyChecks
{
    internal static void Run()
    {
        var replica = new RoomRecordReplica();
        var view = replica.Records;
        var inline = WelcomeAt(7, 3, false);
        inline.Records.Add(Value("old"));
        replica.BeginBaseline(inline);
        Require(replica.Ready && replica.Tick == 7 && replica.InputAcknowledged == 3 && view.Count == 1);

        var first = Part(10, 4, 0, true);
        first.Removed.Add(Key("old"));
        first.Upserts.Add(Value("new-a"));
        Require(replica.Apply(first) == null && view.ContainsKey(new("devices", "old")) &&
            view.Count == 1 && replica.Tick == 7 && replica.InputAcknowledged == 3);
        var last = Part(10, 4, 1, false);
        last.Upserts.Add(Value("new-b"));
        var update = replica.Apply(last);
        Require(update is { Tick: 10, ConsumedInputSequence: 4, Baseline: false } && view.Count == 2 &&
            !view.ContainsKey(new("devices", "old")) && replica.InputAcknowledged == 4);
        Require(replica.Apply(first) == null && view.Count == 2);

        var interrupted = Part(11, 5, 0, true);
        interrupted.Upserts.Add(Value("obsolete"));
        Require(replica.Apply(interrupted) == null);
        replica.BeginBaseline(WelcomeAt(20, 8, true));
        Require(!replica.Ready && view.Count == 0 && replica.Tick == 0 && replica.InputAcknowledged == 0);
        const int count = 3000;
        for (var i = 0; i < count; i += 100)
        {
            bool more = i + 100 < count;
            var part = Part(20, 8, (uint)(i / 100), more);
            for (var id = i; id < i + 100; id++)
                part.Upserts.Add(Value($"west-{id}"));
            var published = replica.Apply(part);
            if (more)
                Require(published == null && !replica.Ready && view.Count == 0 && replica.InputAcknowledged == 0);
            else
                Require(published is { Tick: 20, ConsumedInputSequence: 8, Baseline: true } &&
                    replica.Ready && view.Count == count && !view.ContainsKey(new("devices", "obsolete")));
        }

        // Invalid parts must leave the public dictionary at its previous
        // commit, even when the bad value occurs after a valid removal.
        void Reject(System.Action<RecordPatch> mutate, bool skipFirst = false)
        {
            replica.BeginBaseline(inline);
            if (!skipFirst)
                replica.Apply(first);
            var invalid = last.Clone();
            mutate(invalid);
            try { replica.Apply(invalid); }
            catch (InvalidDataException)
            {
                Require(replica.Tick == 7 && replica.InputAcknowledged == 3 &&
                    view.Count == 1 && view.ContainsKey(new("devices", "old")));
                return;
            }
            throw new InvalidOperationException("Accepted an inconsistent record transaction.");
        }
        Reject(p => p.LastInputSequence++);
        Reject(p => p.Tick++);
        Reject(p => p.PartIndex++, skipFirst: true);
        Reject(p => p.Upserts.Add(Value("new-a")));
        Reject(p => p.Removed.Add(Key("missing")));
        Reject(p => p.Upserts.Add(Value("old")));
        Reject(p =>
        {
            for (var i = 0; i < 128; i++)
                p.Upserts.Add(Value($"over-count-{i}"));
        });
        Reject(p =>
        {
            for (var i = 0; i < 25; i++)
                p.Upserts.Add(new StateRecord { Key = Key($"over-bytes-{i}"), Data = ByteString.CopyFrom(new byte[1024]) });
        });
        CheckProjection();
        Console.WriteLine("Atomic record baselines, area transitions, reconnect, field projection and malformed parts passed.");
        CheckSnapshotParts();
    }

    private static void CheckSnapshotParts()
    {
        const ulong epoch = 6;
        const int partDataBytes = 16 * 1024 - 64;
        var assembler = new SnapshotAssembler();
        assembler.Reset(epoch, 10);

        var snapshot = SnapshotAt(12);
        var parts = Split(new Packet { Snapshot = snapshot }.ToByteArray(), snapshot.Tick);
        Check(parts.Length >= 3 && parts.All(part => DatagramSize(part) <= 16 * 1024), "Unexpected test snapshot size.");
        Check(Apply(parts[^1]) == null && Apply(parts[^1]) == null, "A replayed final fragment completed an incomplete snapshot.");
        foreach (var part in parts.Skip(1).SkipLast(1).Reverse())
            Check(Apply(part) == null, "A partial actor view became visible.");
        var complete = Apply(parts[0]);
        var frame = SnapshotFrame.FromWire(complete ?? throw new InvalidOperationException("Out-of-order snapshot did not complete."));
        Check(complete.Equals(snapshot) && frame.Actors.Length == 2 && frame.Actors[1].Statuses.Length == 3400 &&
            complete.LastMoveSequence == 7 && complete.LastInputSequence == 5 && Apply(parts[0]) == null,
            "Assembly lost actors, acknowledgement watermarks, or once-only completion.");

        var lost = Split(new Packet { Snapshot = SnapshotAt(15) }.ToByteArray(), 15);
        Check(Apply(lost[0]) == null, "A snapshot without its remaining fragments completed.");
        var newer = Split(new Packet { Snapshot = SnapshotAt(18) }.ToByteArray(), 18);
        Check(Apply(newer[^1]) == null && lost.Skip(1).All(part => Apply(part) == null), "A superseded snapshot completed late.");
        assembler.ObserveComplete(17); // A complete small snapshot can still enter the interpolation timeline.
        foreach (var part in newer.SkipLast(2).Reverse())
            Check(Apply(part) == null, "A partially received snapshot completed alongside a late small snapshot.");
        Check(Apply(newer[^2]) is { Tick: 18 }, "A late complete small snapshot cleared the newest assembly.");

        var interrupted = Split(new Packet { Snapshot = SnapshotAt(21) }.ToByteArray(), 21);
        Check(Apply(interrupted[0]) == null, "Unexpected completed assembly.");
        assembler.ObserveComplete(22);
        Check(interrupted.Skip(1).All(part => Apply(part) == null), "A complete small snapshot did not evict an older assembly.");

        var reconnect = Split(new Packet { Snapshot = SnapshotAt(27) }.ToByteArray(), 27);
        Check(Apply(reconnect[0]) == null, "Unexpected completed assembly before reconnect.");
        assembler.Reset(epoch, 26);
        Check(parts.All(part => Apply(part) == null), "A previous connection's snapshot crossed its new baseline.");
        foreach (var part in reconnect.Skip(1))
            Check(Apply(part) == null, "A partial pre-reconnect snapshot leaked into the new connection.");
        Check(Apply(reconnect[0]) is { Tick: 27 }, "Assembly did not restart from the new baseline.");

        var maxSnapshot = new Snapshot { Epoch = epoch, Tick = 30 };
        maxSnapshot.Actors.Add(new Actor { Id = 1, Data = ByteString.CopyFrom(new byte[65_400]) });
        var maxPacket = new Packet { Snapshot = maxSnapshot };
        maxSnapshot.Actors[0].Data = ByteString.CopyFrom(new byte[65_400 + 65_536 - maxPacket.CalculateSize()]);
        var maxParts = Split(maxPacket.ToByteArray(), 30);
        Check(maxPacket.CalculateSize() == 65_536 && maxParts.Length == 5 && maxParts[^1].Data.Length == 256,
            "The test did not exercise the five-part boundary.");
        foreach (var part in maxParts.Reverse().SkipLast(1))
            Check(Apply(part) == null, "The maximum snapshot completed without all five parts.");
        Check(Apply(maxParts[0])?.Equals(maxSnapshot) == true, "A maximum-sized snapshot was not reassembled.");

        var valid = Split(new Packet { Snapshot = SnapshotAt(33) }.ToByteArray(), 33);
        foreach (var mutate in new System.Action<SnapshotPart>[]
        {
            part => part.TotalBytes = 16 * 1024,
            part => part.TotalBytes = 64 * 1024 + 1,
            part => part.Index = uint.MaxValue,
            part => part.Tick = 1UL << 52,
            part => part.Data = ByteString.CopyFrom(part.Data.Span[1..]),
        })
        {
            var bad = valid[0].Clone();
            mutate(bad);
            Reject(() => Apply(bad));
        }
        var oldEpoch = valid[0].Clone();
        oldEpoch.Epoch--;
        Check(Apply(oldEpoch) == null, "A fragment for another epoch entered the assembly.");
        Reject(() => assembler.Apply(valid[0], unreliable: false, DatagramSize(valid[0])));
        Reject(() => assembler.Apply(valid[0], unreliable: true, 16 * 1024 + 1));
        Check(Apply(valid[0]) == null, "Unexpected completion while checking duplicate integrity.");
        var duplicate = valid[0].Clone();
        duplicate.Data = ByteString.CopyFrom(new byte[partDataBytes]);
        Reject(() => Apply(duplicate));
        var changed = valid[1].Clone();
        changed.TotalBytes++;
        Reject(() => Apply(changed));

        var wrongTick = Split(new Packet { Snapshot = SnapshotAt(36) }.ToByteArray(), 39);
        RejectEnvelope(wrongTick);
        var wrongEpoch = SnapshotAt(42);
        wrongEpoch.Epoch--;
        RejectEnvelope(Split(new Packet { Snapshot = wrongEpoch }.ToByteArray(), 42));
        var mixed = new Packet { Ping = new Ping { Epoch = epoch, Nonce = 1 } }.ToByteArray()
            .Concat(new Packet { Snapshot = SnapshotAt(45) }.ToByteArray()).ToArray();
        RejectEnvelope(Split(mixed, 45));
        var trailing = new Packet { Snapshot = SnapshotAt(48) }.ToByteArray()
            .Concat(new Packet { Pong = new Pong { Epoch = epoch, Nonce = 1 } }.ToByteArray()).ToArray();
        RejectEnvelope(Split(trailing, 48));
        Console.WriteLine("Snapshot fragments preserve atomic views across loss, reordering, duplicates, and reconnect.");

        Snapshot? Apply(SnapshotPart part) => assembler.Apply(part, unreliable: true, DatagramSize(part));

        void RejectEnvelope(SnapshotPart[] packetParts)
        {
            foreach (var part in packetParts.SkipLast(1))
                Check(Apply(part) == null, "Malformed snapshot escaped partial assembly.");
            Reject(() => Apply(packetParts[^1]));
        }

        static int DatagramSize(SnapshotPart part) => new Packet { SnapshotPart = part }.CalculateSize();

        static Snapshot SnapshotAt(ulong tick)
        {
            var large = new Actor { Id = 2 };
            for (uint id = 1; id <= 3400; id++)
                large.Statuses.Add(new Astra.Network.Wire.ActorStatus { Id = id, ExpiresAtTick = (1UL << 48) + id });
            return new Snapshot { Epoch = epoch, Tick = tick, LastMoveSequence = 7, LastInputSequence = 5,
                Actors = { new Actor { Id = 1 }, large } };
        }

        static SnapshotPart[] Split(byte[] payload, ulong tick) => Enumerable.Range(0, (payload.Length + partDataBytes - 1) / partDataBytes)
            .Select(index => new SnapshotPart { Epoch = epoch, Tick = tick, TotalBytes = (uint)payload.Length, Index = (uint)index,
                Data = ByteString.CopyFrom(payload.AsSpan(index * partDataBytes, Math.Min(partDataBytes, payload.Length - index * partDataBytes))) })
            .ToArray();

        static void Check(bool condition, string message)
        {
            if (!condition)
                throw new InvalidOperationException(message);
        }

        static void Reject(System.Action apply)
        {
            try { apply(); }
            catch (InvalidDataException) { return; }
            throw new InvalidOperationException("Accepted a malformed snapshot fragment or envelope.");
        }
    }

    private static void CheckProjection()
    {
        const string angleId = "gate.north.angle", speedId = "gate.north.speed", stableId = "gate.north.stable";
        const string labelId = "gate.north.label", readyId = "gate.north.ready";
        var angle = new RoomRecordKey("devices", angleId);
        var speed = new RoomRecordKey("devices", speedId);
        var stable = new RoomRecordKey("devices", stableId);
        var label = new RoomRecordKey("devices", labelId);
        var ready = new RoomRecordKey("devices", readyId);
        var fields = new CollectionContract { Collection = "devices" };
        fields.Fields.Add("angle", "float64");
        fields.Fields.Add("speed", "int64");
        fields.Fields.Add("stable", "bool");
        fields.Fields.Add("label", "string");
        fields.Fields.Add("ready", "bool");
        fields.UnreliableFields.Add(["angle", "speed", "label", "ready"]);
        var contracts = new StateContracts();
        contracts.Collections.Add(fields);
        var schema = StateSchema.Parse("""
            {"version":1,"collection":"devices","fields":[
              {"name":"angle","type":"float64","unreliable":true,"interpolate":true},
              {"name":"ready","type":"bool","unreliable":true},
              {"name":"label","type":"string","unreliable":true},
              {"name":"stable","type":"bool"}]}
            """);
        schema.CheckContract(contracts);
        var wrongPolicy = contracts.Clone();
        wrongPolicy.Collections[0].UnreliableFields.Clear();
        RejectProjection(() => schema.CheckContract(wrongPolicy));

        var baseline = WelcomeAt(7, 3, false);
        baseline.StateContracts = contracts;
        baseline.Records.Add(Value(angleId, "10"));
        baseline.Records.Add(Value(speedId, "2"));
        baseline.Records.Add(Value(stableId, "false"));
        baseline.Records.Add(Value(labelId, "\"seed\""));
        var replica = new RoomRecordReplica();
        replica.BeginBaseline(baseline);
        Require(Projected(angle, 7, 7, "10") && Projected(speed, 7, 7, "2") && !replica.TryGetProjection(stable, out _));
        Require(Projected(label, 7, 7, "\"seed\"") && !replica.TryGetProjection(ready, out _));

        var eventStream = new RoomEventStream();
        var fenced = new Events { Epoch = 1, Tick = 12, AfterRecordsTick = 12 };
        fenced.Items.Add(new WorldEvent { Kind = 1 });
        Require(eventStream.Receive(fenced, replica) && eventStream.Delivered.IsEmpty);
        Require(replica.ApplyProjection(Projection(15, (angleId, 7, "20"), (labelId, 7, "\"updated\""),
            (stableId, 7, "true"), (readyId, 7, "true"))));
        Require(replica.ApplyProjection(Projection(14, (speedId, 7, "4"))) &&
            !replica.ApplyProjection(Projection(13, (angleId, 7, "99"))) &&
            !replica.ApplyProjection(Projection(15, (angleId, 7, "99"))));
        Require(Projected(angle, 7, 15, "20") && Projected(speed, 7, 14, "4") &&
            !replica.TryGetProjection(stable, out _) && replica.Tick == 7 && replica.InputAcknowledged == 3 &&
            System.Text.Encoding.UTF8.GetString(replica.Records[angle].Span) == "10");
        Require(Projected(label, 7, 15, "\"updated\"") && !replica.TryGetProjection(ready, out _));
        eventStream.Release(replica);
        Require(eventStream.Delivered.IsEmpty);

        var first = Part(12, 5, 0, true);
        first.Upserts.Add(Value(angleId, "10")); // Same data and key, new reliable anchor.
        first.Removed.Add(Key(speedId));
        Require(replica.Apply(first) == null && Projected(angle, 7, 15, "20") && Projected(speed, 7, 14, "4"));
        Require(!replica.ApplyProjection(Projection(16, (angleId, 12, "30"))) &&
            replica.ApplyProjection(Projection(16, (angleId, 7, "21"))));
        var last = Part(12, 5, 1, false);
        last.Upserts.Add(Value(stableId, "true"));
        last.Upserts.Add(Value(readyId, "false"));
        Require(replica.Apply(last) is { Tick: 12, ConsumedInputSequence: 5 } && Projected(angle, 12, 12, "10") &&
            !replica.TryGetProjection(speed, out _) && !replica.ApplyProjection(Projection(17, (angleId, 7, "100"), (speedId, 7, "100"))));
        eventStream.Release(replica);
        Require(eventStream.Delivered.Length == 1 && eventStream.Delivered[0].Tick == 12);
        Require(replica.ApplyProjection(Projection(18, (angleId, 12, "30"), (readyId, 12, "true"))) &&
            Projected(angle, 12, 18, "30") && Projected(ready, 12, 18, "true"));

        RejectProjection(() => replica.ApplyProjection(Projection(19, (angleId, 12, "40"), (angleId, 12, "41"))));
        RejectProjection(() => replica.ApplyProjection(Projection(19, (angleId, 20, "40"))));
        RejectProjection(() => replica.ApplyProjection(Projection(19,
            Enumerable.Range(0, 129).Select(i => ($"gate.{i}.angle", 12UL, "40")).ToArray())));
        RejectProjection(() => replica.ApplyProjection(Projection(19,
            Enumerable.Range(0, 17).Select(i => ($"gate.{i}.angle", 12UL, new string('x', 1024))).ToArray())));
        Require(Projected(angle, 12, 18, "30"));

        var reconnect = WelcomeAt(25, 6, true);
        reconnect.StateContracts = contracts;
        replica.BeginBaseline(reconnect);
        Require(!replica.Ready && !replica.TryGetProjection(angle, out _) &&
            !replica.ApplyProjection(Projection(26, (angleId, 25, "40"))));
        var reconnectPart = Part(25, 6, 0, false);
        reconnectPart.Upserts.Add(Value(angleId, "35"));
        Require(replica.Apply(reconnectPart) is { Baseline: true } && Projected(angle, 25, 25, "35") &&
            !replica.ApplyProjection(Projection(28, (angleId, 12, "99"))) &&
            replica.ApplyProjection(Projection(27, (angleId, 25, "40"))) && Projected(angle, 25, 27, "40"));

        var broken = baseline.Clone();
        broken.StateContracts.Collections[0].UnreliableFields.Add("undeclared");
        RejectProjection(() => replica.BeginBaseline(broken));

        Require(Equals(StateSchema.ReadValue("bool", "true"u8), true) &&
            Equals(StateSchema.ReadValue("int64", "-9223372036854775808"u8), long.MinValue) &&
            Equals(StateSchema.ReadValue("float64", "2.5e1"u8), 25d) &&
            Equals(StateSchema.ReadValue("string", "\"\\ud83c\\udf0a\\/ok\""u8), "\U0001f30a/ok"));
        RejectProjection(() => StateSchema.ReadValue("string", "\"\\ud800\""u8));
        RejectProjection(() => StateSchema.ReadValue("string", "\"\\udc00\""u8));
        RejectProjection(() => StateSchema.ReadValue("string", "null"u8));

        bool Projected(RoomRecordKey key, ulong anchor, ulong tick, string value) =>
            replica.TryGetProjection(key, out var sample) && sample.AnchorTick == anchor && sample.Tick == tick &&
            System.Text.Encoding.UTF8.GetString(sample.Data.Span) == value;
    }

    private static void RejectProjection(System.Action apply)
    {
        try { apply(); }
        catch (InvalidDataException) { return; }
        throw new InvalidOperationException("Accepted an invalid record projection or policy.");
    }

    private static RecordProjection Projection(ulong tick, params (string Id, ulong Anchor, string Value)[] fields)
    {
        var packet = new RecordProjection { Epoch = 1, Tick = tick };
        foreach (var (id, anchor, value) in fields)
            packet.Items.Add(new ProjectedRecord { Key = Key(id), AnchorTick = anchor, Data = ByteString.CopyFromUtf8(value) });
        return packet;
    }

    private static void Require(bool condition)
    {
        if (!condition)
            throw new InvalidOperationException("Incorrect authoritative record assembly.");
    }

    private static Welcome WelcomeAt(ulong tick, ulong input, bool pending) => new()
    {
        Baseline = new Snapshot { Tick = tick, LastInputSequence = input }, RecordBaselinePending = pending,
    };

    private static RecordPatch Part(ulong tick, ulong input, uint index, bool more) => new()
    {
        Epoch = 1, Tick = tick, LastInputSequence = input, PartIndex = index, MoreParts = more,
    };

    private static RecordKey Key(string id) => new() { Collection = "devices", Id = id };
    private static StateRecord Value(string id, string? data = null) => new() { Key = Key(id), Data = ByteString.CopyFromUtf8(data ?? id) };
}
