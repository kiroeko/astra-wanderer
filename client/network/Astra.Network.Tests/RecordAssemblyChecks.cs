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
        Console.WriteLine("Atomic record baselines, area transitions, reconnect and malformed parts passed.");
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
    private static StateRecord Value(string id) => new() { Key = Key(id), Data = ByteString.CopyFromUtf8(id) };
}
