using System.Diagnostics;
using System.Globalization;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static class TargetedEvents
{
    private const string Room = "targeted-events";
    private const uint Trigger = 31;
    private const int PersonalRecords = 28;
    private const uint Only = 1, Except = 2, Public = 3, AfterPersonalRecords = 4, IncludeAndExclude = 7;

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true };
        using var first = new GameClient(options);
        using var second = new GameClient(options);
        using var third = new GameClient(options);
        var players = new[] { new Player(first), new Player(second), new Player(third) };

        first.Connect(address, Room, "sender"u8);
        Until(() => first.State == ClientState.Active, "joining the sender", players);
        second.Connect(address, Room, "peer"u8);
        Until(() => second.State == ClientState.Active, "joining the second seat", players);
        third.Connect(address, Room, "witness"u8);
        Until(() => players.All(player => player.Client.LatestActors.Length == 3), "seeing all three actors in one AOI", players);
        Require(first.ActorId == 1 && second.ActorId == 2 && third.ActorId == 3,
            "Unexpected actor IDs for the sequentially seated test players.");

        VerifyRound(players[0], 1, players);
        VerifyRound(players[1], 2, players);

        var firstEpoch = first.Epoch;
        var firstToken = first.CopyResumeToken();
        var beforeReconnect = first.RecordsTick;
        first.Disconnect();
        first.Reconnect();
        Until(() => first.State == ClientState.Active && first.RecordsReady && first.RecordsTick > beforeReconnect,
            "restoring the personal record baseline", players);
        Require(first.ActorId == 1 && first.Epoch == firstEpoch && first.CopyResumeToken().SequenceEqual(firstToken),
            "Reconnect did not restore the original seat.");
        players[0].CheckPersonalRecords(1);

        VerifyRound(players[0], 3, players);
        Console.WriteLine("Three same-AOI GNS clients verified single-seat targeting, exclusions, broadcasts, binary payloads, " +
            "sparse event indices, a personal state fence and no historical delivery after reconnection.");
    }

    private static void VerifyRound(Player sender, int round, Player[] players)
    {
        Require(sender.Client.TryQueueAction(Trigger, [], out var sequence), "Could not queue the targeted test action.");
        Until(() => sender.Receipts.Contains(sequence) && players.All(player =>
            Expected(player.Client.ActorId, sender.Client.ActorId).All(kind => player.Events.ContainsKey((round, kind)))),
            $"receiving round {round} of targeted events", players);
        var sourceTick = sender.Events[(round, Only)];
        foreach (var player in players)
        {
            var actual = player.Events.Where(entry => entry.Key.Round == round).ToArray();
            Require(actual.Select(entry => entry.Key.Kind).ToHashSet().SetEquals(Expected(player.Client.ActorId, sender.Client.ActorId)) &&
                actual.All(entry => entry.Value == sourceTick), $"Actor {player.Client.ActorId} saw the wrong frame projection.");
        }
    }

    private static uint[] Expected(uint player, uint sender) => player == sender
        ? [Only, Public, AfterPersonalRecords] : player == 3 ? [Except, Public, IncludeAndExclude] : [Except, Public];

    private static void Until(Func<bool> condition, string operation, Player[] players)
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
        internal Dictionary<(int Round, uint Kind), ulong> Events { get; } = [];
        internal HashSet<ulong> Receipts { get; } = [];

        internal void Pump()
        {
            Client.Update();
            Require(Client.State is not (ClientState.Disconnected or ClientState.Failed),
                $"Unexpected UDP disconnect for actor {Client.ActorId}: {Client.Error} ({Client.TransportReason}).");
            Require(Client.Records.Count is 0 or PersonalRecords, "A partial personal record projection reached the SDK view.");
            foreach (var result in Client.Results)
                Require(result.Code == ResultCode.Applied && Receipts.Add(result.Sequence),
                    $"Unexpected action receipt for actor {Client.ActorId}: {result}.");
            foreach (var notice in Client.Events)
            {
                var sender = notice.Value == 2 ? 2u : 1u;
                Require(notice.Value is >= 1 and <= 3 && notice.Source == sender && notice.Target == 0 &&
                    Expected(Client.ActorId, sender).Contains(notice.Kind) && notice.Index == (int)notice.Kind - 1 &&
                    notice.Payload.Span is [0, 0x80, 0xff, var kind, var round] && kind == notice.Kind && round == notice.Value &&
                    Events.TryAdd((notice.Value, notice.Kind), notice.Tick),
                    $"Unexpected, reordered or repeated event {notice} for actor {Client.ActorId}.");
                if (notice.Kind == AfterPersonalRecords)
                    CheckPersonalRecords((byte)notice.Value);
            }
        }

        internal void CheckPersonalRecords(byte round)
        {
            Require(Client.RecordsReady && Client.Records.Count == PersonalRecords,
                $"Actor {Client.ActorId} did not commit the complete personal view.");
            for (var slot = 0; slot < PersonalRecords; ++slot)
            {
                var id = string.Create(CultureInfo.InvariantCulture, $"{Client.ActorId}-{slot:D2}");
                Require(Client.Records.TryGetValue(new("personal", id), out var data) && data.Length == 1024 &&
                    data.Span.IndexOfAnyExcept(round) < 0, $"Wrong personal record {id} for actor {Client.ActorId}.");
            }
        }
    }

    private static void Require(bool valid, string message)
    {
        if (!valid) throw new InvalidOperationException(message);
    }
}
