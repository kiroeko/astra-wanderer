using System.Buffers.Binary;
using System.Diagnostics;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static class HotObjectCombat
{
    internal static void Run(string address)
    {
        const int count = 192, duration = 180;
        var deviceKeys = Enumerable.Range(0, count).Select(i => new RoomRecordKey("devices", i.ToString())).ToArray();
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var clients = Enumerable.Range(0, 3).Select(_ => new GameClient(new() { AllowDirectIp = true })).ToArray();
        var receipts = clients.Select(_ => new HashSet<ulong>()).ToArray();
        var events = clients.Select(_ => new HashSet<(uint Actor, ulong Sequence)>()).ToArray();
        var sent = clients.Select(_ => new HashSet<ulong>()).ToArray();
        var snapshots = new int[3];
        var positions = clients.Select(_ => new HashSet<int>()).ToArray();
        var batches = new int[3];
        ulong start = 0, startSequence = 0;
        try
        {
            for (var i = 0; i < clients.Length; i++)
            {
                var seat = i;
                var c = clients[i];
                c.AuthorityUpdated += update =>
                {
                    if (update.Stream == AuthorityStream.Records)
                    {
                        var expectedCount = seat == 2 ? 0 : count;
                        Require(c.Records.Count == expectedCount, "Partial or out-of-area device view.");
                        for (var index = 0; index < expectedCount; index++)
                        {
                            Require(c.Records.TryGetValue(deviceKeys[index], out var value), "Device key missing from view.");
                            var revision = BinaryPrimitives.ReadUInt64LittleEndian(value.Span);
                            Require(revision == (update.Baseline ? 0 : update.Tick), "Device page mixed source ticks.");
                        }
                        if (!update.Baseline) batches[seat]++;
                    }
                    if (update.Stream == AuthorityStream.Snapshot && start != 0 && update.Tick >= start && update.Tick - start < duration)
                    {
                        snapshots[seat]++;
                        foreach (var actor in c.LatestActors)
                        {
                            bool remote = actor.Id == clients[2].ActorId;
                            Require(remote == (seat == 2), "Out-of-area actor in combat snapshot.");
                            if (update.Tick > start)
                            {
                                var phase = (update.Tick - start) % 12;
                                var active = actor.TryGetStatus(333, out var status);
                                Require(active == (phase < 6) && (!active || status.ExpiresAtTick == update.Tick + 6 - phase),
                                    "Regional traffic delayed or corrupted a visible actor's public status.");
                            }
                            if (actor.Id == c.ActorId) positions[seat].Add(actor.Position.Z);
                        }
                    }
                };
                c.Connect(address, "hot-objects", [(byte)i]);
            }
            Until(() => clients.All(c => c.RecordsReady), "three regional baselines");
            Require(clients[0].TryQueueAction(1, [], out startSequence), "Unable to start object changes.");
            Until(() => start != 0, "start receipt");
            // Queue each actor's own actions while the hot region changes every tick.
            var next = start + 6;
            Until(() =>
            {
                if (next < start + duration - 3 && clients[0].LatestTick >= next)
                {
                    for (var i = 0; i < clients.Length; i++)
                    {
                        Require(clients[i].TryQueueAction(2, [], out var sequence), "Action queue starved.");
                        sent[i].Add(sequence);
                    }
                    next += 10;
                }
                return clients.All(c => c.LatestTick >= start + duration) && next >= start + duration - 3;
            }, "sustained combat");
            Until(() => clients[0].RecordsTick == start + duration - 1 && clients[1].RecordsTick == start + duration - 1 &&
                receipts.Select((set, i) => set.SetEquals(sent[i])).All(done => done) &&
                events[0].Count == sent[0].Count + sent[1].Count && events[1].Count == events[0].Count &&
                events[2].Count == sent[2].Count, "final regional state and every combat confirmation");
            for (var i = 0; i < clients.Length; i++)
            {
                Require(snapshots[i] >= 40 && positions[i].Count >= 8 && clients[i].LastMoveAcknowledged >= 35,
                    $"Combat or movement stalled for seat {i}: snapshots={snapshots[i]}, positions={positions[i].Count}.");
                var expected = sent.SelectMany((seqs, actor) => (actor == 2) == (i == 2)
                    ? seqs.Select(seq => (clients[actor].ActorId, seq)) : []);
                Require(events[i].SetEquals(expected), "Combat effects crossed neighborhoods or went missing.");
            }
            Require(batches[0] > 1 && batches[1] > 1 && batches[2] == 0, "Incorrect regional update delivery.");
            Console.WriteLine($"180 ticks, SDK snapshots [{string.Join(",", snapshots)}], complete device updates " +
                $"[{string.Join(",", batches)}], confirmed combat actions [{string.Join(",", receipts.Select(s => s.Count))}].");
        }
        finally { foreach (var c in clients) c.Dispose(); }

        void Until(Func<bool> ready, string phase)
        {
            var clock = Stopwatch.StartNew();
            while (!ready())
            {
                if (clock.Elapsed.TotalSeconds > 8)
                    throw new TimeoutException($"{phase}: ticks={string.Join(",", clients.Select(c => c.LatestTick))}, records={string.Join(",", clients.Select(c => c.RecordsTick))}.");
                for (var i = 0; i < clients.Length; i++)
                {
                    var c = clients[i];
                    c.Update(new(0, c.LatestTick / 24 % 2 == 0 ? 1 : -1));
                    Require(c.State is not (ClientState.Failed or ClientState.Disconnected), $"Unexpected disconnect: {c.Error}.");
                    foreach (var result in c.Results)
                    {
                        Require(result.Code == ResultCode.Applied, "Rejected combat action.");
                        if (i == 0 && result.Sequence == startSequence) start = result.Tick;
                        else Require(receipts[i].Add(result.Sequence), "Duplicate action result.");
                    }
                    foreach (var e in c.Events)
                        Require(e.Kind == 2 && events[i].Add((e.Source, (ulong)e.Value)), "Unexpected or duplicate combat event.");
                }
                Thread.Sleep(2);
            }
        }
    }

    private static void Require(bool success, string message)
    {
        if (!success) throw new InvalidOperationException(message);
    }
}
