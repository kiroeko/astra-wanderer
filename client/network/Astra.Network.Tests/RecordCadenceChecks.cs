using System.Diagnostics;
using Astra.Network;
using Astra.Network.Wire;

internal static class RecordCadenceChecks
{
    private const string Room = "record-cadence";
    private const uint Mutate = 32, Immediate = 1, AfterRecords = 2;
    private const ulong Interval = 6;
    private static readonly RoomRecordKey Key = new("fixture", "cadence");

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var client = new GameClient(new ClientOptions { AllowDirectIp = true });
        var receipts = new Dictionary<ulong, ActionReceipt>();
        var events = new Dictionary<(int Value, uint Kind), ulong>();
        client.Connect(address, Room, "player"u8);
        Await(() => client.State == ClientState.Active && client.RecordsReady, "joining the paused room");
        var baseline = client.RecordsTick;
        Require(Value() == 0, "The paused room did not send its initial record baseline.");

        var first = Send(1);
        VerifyPaused(first, baseline, pending: 1);
        var requested = Send(2);
        Await(() => events.ContainsKey((1, AfterRecords)), "receiving the manually published record and its event");
        var manual = client.RecordsTick;
        Require(manual >= requested.Tick && events[(1, AfterRecords)] == first.Tick,
            "Manual publication did not keep the event's original tick.");

        var next = Send(3);
        VerifyPaused(next, manual, pending: 2);
        var resumed = Send(4);
        Await(() => events.ContainsKey((2, AfterRecords)), "receiving the first periodic record and its event");
        var periodic = client.RecordsTick;
        Require(periodic >= resumed.Tick + Interval && events[(2, AfterRecords)] == next.Tick,
            "Resuming published before one interval elapsed or changed the event's original tick.");

        var last = Send(5);
        Await(() => events.ContainsKey((3, AfterRecords)), "receiving another periodic record and its event");
        Require(client.RecordsTick > periodic && (client.RecordsTick - periodic) % Interval == 0 &&
            events[(3, AfterRecords)] == last.Tick,
            "Later records did not follow the same publication phase.");
        Console.WriteLine("GNS record cadence verified: paused baselines, advancing snapshots and receipts, " +
            "manual publication, same-tick event metadata and resumed periodic publication.");

        byte Value() => client.Records[Key].Span[0];

        void VerifyPaused(ActionReceipt action, ulong expectedRevision, int pending)
        {
            Await(() => client.LatestTick >= action.Tick + Interval && events.ContainsKey((pending, Immediate)),
                $"receiving snapshots, receipt and immediate event for paused update {pending}");
            Require(client.RecordsTick == expectedRevision && Value() == pending - 1 &&
                !events.ContainsKey((pending, AfterRecords)) && events[(pending, Immediate)] == action.Tick,
                "A paused update published a new record or released its fenced event.");
        }

        ActionReceipt Send(byte phase)
        {
            Require(client.TryQueueAction(Mutate, [phase], out var sequence), $"Could not send phase {phase}.");
            Await(() => receipts.ContainsKey(sequence), $"receiving receipt for phase {phase}");
            var receipt = receipts[sequence];
            Require(receipt.Code == ResultCode.Applied, $"Phase {phase} was rejected: {receipt}.");
            return receipt;
        }

        void Await(Func<bool> done, string operation)
        {
            var timer = Stopwatch.StartNew();
            while (!done())
            {
                if (timer.Elapsed > TimeSpan.FromSeconds(5))
                    throw new TimeoutException($"Timed out {operation}. Snapshot {client.LatestTick}, records {client.RecordsTick}.");
                client.Update();
                Require(client.State is not (ClientState.Disconnected or ClientState.Failed),
                    $"Connection ended while {operation}: {client.Error} ({client.TransportReason}).");
                foreach (var receipt in client.Results)
                    Require(receipts.TryAdd(receipt.Sequence, receipt), $"Duplicate receipt {receipt.Sequence}.");
                foreach (var notice in client.Events)
                {
                    Require(notice.Source == client.ActorId && notice.Value is >= 1 and <= 3 &&
                        notice.Kind is Immediate or AfterRecords && events.TryAdd((notice.Value, notice.Kind), notice.Tick),
                        $"Unexpected event {notice}.");
                    if (notice.Kind == AfterRecords)
                        Require(client.RecordsTick >= notice.Tick && Value() == notice.Value,
                            $"Received fenced event {notice.Value} before its record was committed.");
                }
                Thread.Sleep(4);
            }
        }
    }

    private static void Require(bool valid, string message)
    {
        if (!valid) throw new InvalidOperationException(message);
    }
}
