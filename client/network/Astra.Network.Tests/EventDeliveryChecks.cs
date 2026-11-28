using System.Diagnostics;
using Astra.Network;
using Astra.Network.Wire;

internal static class EventDeliveryChecks
{
    private const string Room = "event-delivery";
    private const uint Trigger = 33, Immediate = 1, Nearby = 2, AfterRecords = 3, Targeted = 4;
    private static readonly RoomRecordKey Key = new("fixture", "delivery");

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true };
        using var first = new GameClient(options);
        using var second = new GameClient(options);
        var alice = new Player(first);
        var bob = new Player(second);
        first.Connect(address, Room, "alice"u8);
        Until(() => first.State == ClientState.Active && first.RecordsReady, "joining the first seat", alice);
        second.Connect(address, Room, "bob"u8);
        Until(() => second.State == ClientState.Active && second.RecordsReady && first.LatestActors.Length == 2,
            "joining the second seat", alice, bob);
        Require(first.ActorId == 1 && second.ActorId == 2 && alice.Round == 0 && bob.Round == 0,
            "The test clients did not get their expected seats and record baselines.");

        VerifyRound(1, alice, bob);
        VerifyRound(2, alice, bob);
        VerifyRound(3, alice, bob);

        var epoch = first.Epoch;
        var token = first.CopyResumeToken();
        var oldTick = first.RecordsTick;
        first.Disconnect();
        first.Reconnect();
        Until(() => first.State == ClientState.Active && first.RecordsReady && first.RecordsTick > oldTick,
            "resuming the first seat", alice, bob);
        Require(first.ActorId == 1 && first.Epoch == epoch && first.CopyResumeToken().SequenceEqual(token) && alice.Round == 3,
            "The returning seat did not get the current record baseline.");

        VerifyRound(4, alice, bob);
        Console.WriteLine("GNS event delivery verified for all three lanes, per-seat AOI and recipients, " +
            "one congested unreliable send, injected stale/duplicate packets and same-seat resumption.");
    }

    private static void VerifyRound(byte round, Player alice, Player bob)
    {
        Require(alice.Client.TryQueueAction(Trigger, [round], out var sequence), $"Could not queue round {round}.");
        Until(() => alice.Receipts.TryGetValue(sequence, out var receipt) &&
            alice.Client.LatestTick > receipt.Tick && bob.Client.LatestTick > receipt.Tick &&
            Expected(1, round).All(kind => alice.Events.ContainsKey((round, kind))) &&
            Expected(2, round).All(kind => bob.Events.ContainsKey((round, kind))),
            $"receiving round {round} alongside the next snapshots", alice, bob);

        var tick = alice.Receipts[sequence].Tick;
        foreach (var player in new[] { alice, bob })
        {
            var received = player.Events.Where(entry => entry.Key.Round == round).ToArray();
            Require(received.Select(entry => entry.Key.Kind).ToHashSet().SetEquals(Expected(player.Client.ActorId, round)) &&
                received.All(entry => entry.Value == tick) && player.Round == round,
                $"Actor {player.Client.ActorId} saw an incorrect or incomplete frame projection for round {round}.");
        }
    }

    private static uint[] Expected(uint actor, int round) => actor == 2
        ? [Immediate, AfterRecords, Targeted] : round == 2 ? [Immediate, AfterRecords] : [Immediate, Nearby, AfterRecords];

    private static void Until(Func<bool> condition, string operation, params Player[] players)
    {
        var timer = Stopwatch.StartNew();
        while (!condition())
        {
            if (timer.Elapsed > TimeSpan.FromSeconds(5))
                throw new TimeoutException($"Timed out {operation}.");
            foreach (var player in players)
                player.Pump();
            Thread.Sleep(4);
        }
    }

    private sealed class Player(GameClient client)
    {
        internal GameClient Client { get; } = client;
        internal byte Round => Client.Records[Key].Span[0];
        internal Dictionary<(int Round, uint Kind), ulong> Events { get; } = [];
        internal Dictionary<ulong, ActionReceipt> Receipts { get; } = [];

        internal void Pump()
        {
            Client.Update();
            Require(Client.State is not (ClientState.Disconnected or ClientState.Failed),
                $"Unexpected UDP disconnect for actor {Client.ActorId}: {Client.Error} ({Client.TransportReason}).");
            foreach (var receipt in Client.Results)
                Require(receipt.Code == ResultCode.Applied && Receipts.TryAdd(receipt.Sequence, receipt),
                    $"Unexpected action receipt for actor {Client.ActorId}: {receipt}.");
            foreach (var notice in Client.Events)
            {
                Require(notice.Value is >= 1 and <= 4 && notice.Source == 1 && notice.Target == 0 &&
                    Expected(Client.ActorId, notice.Value).Contains(notice.Kind) && notice.Index == (int)notice.Kind - 1 &&
                    notice.Unreliable == (notice.Kind is Nearby or Targeted) &&
                    notice.Payload.Span is [var round, var kind] && round == notice.Value && kind == notice.Kind &&
                    Events.TryAdd((notice.Value, notice.Kind), notice.Tick),
                    $"Unexpected or repeated event {notice} for actor {Client.ActorId}.");
                if (notice.Kind == AfterRecords)
                    Require(Client.RecordsReady && Client.RecordsTick >= notice.Tick && Round == notice.Value,
                        $"Actor {Client.ActorId} received a record-dependent event before the record was committed.");
            }
        }
    }

    private static void Require(bool valid, string message)
    {
        if (!valid) throw new InvalidOperationException(message);
    }
}
