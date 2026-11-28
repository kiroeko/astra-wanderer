using System.Diagnostics;
using System.Text.Json;
using Astra.Network;
using Astra.Network.Wire;

internal static class RecordProjectionChecks
{
    private const string Room = "record-projection";
    private const uint Trigger = 34, AfterRecords = 12;
    private const ulong Interval = 6;
    private static readonly RoomRecordKey AngleKey = new("doors", "door.angle");
    private static readonly RoomRecordKey PhaseKey = new("fixture", "projection-phase");
    private static readonly StateSchema Schema = StateSchema.Parse("""
        {"version":1,"collection":"doors","fields":[
          {"name":"angle","type":"float64","interpolate":true,"unreliable":true},
          {"name":"mode","type":"int64"}]}
        """);

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true };
        using var first = new GameClient(options);
        using var second = new GameClient(options);
        using var alice = new Player(first);
        using var bob = new Player(second);
        first.Connect(address, Room, "alice"u8);
        Until(() => first.State == ClientState.Active && first.RecordsReady, "Alice's reliable baseline", alice);
        var firstAnchor = first.RecordsTick;
        Require(alice.Binding.Latest is { Angle: 10, Mode: 0 } &&
            first.TryGetProjectedRecord(AngleKey, out var seed) && seed.AnchorTick == firstAnchor && Angle(seed) == 10,
            "The first seat did not seed the projected field from its reliable baseline.");

        second.Connect(address, Room, "bob"u8);
        Until(() => second.State == ClientState.Active && second.RecordsReady && first.LatestActors.Length == 2 &&
            first.TryGetProjectedRecord(AngleKey, out var sample) && sample.Tick > firstAnchor,
            "both seats and an initial UDP sample", alice, bob);
        Require(first.ActorId == 1 && second.ActorId == 2 && bob.Binding.Latest == null &&
            !second.TryGetProjectedRecord(AngleKey, out _), "The far seat observed the door before entering its area.");

        var changed = Send(1);
        var reliableTick = first.RecordsTick;
        Until(() => IsProjected(alice, 25), "periodic refresh after a lost mutation datagram", alice, bob);
        var recovered = Projected(alice);
        Require(first.RecordsTick == reliableTick && reliableTick >= changed.Tick &&
            recovered.Tick >= changed.Tick + Interval && recovered.AnchorTick == firstAnchor &&
            alice.Binding.Latest is { Angle: 10, Mode: 1 } && !second.TryGetProjectedRecord(AngleKey, out _),
            "A projected value advanced reliable state, missed convergence, or crossed AOI.");
        alice.CheckProjectionBlend();
        alice.CheckRender(recovered, 25, 1);
        alice.MinimumAngle = 25;

        Send(2);
        Require(alice.Binding.Latest == null && !first.TryGetProjectedRecord(AngleKey, out _) &&
            bob.Binding.Latest is { Angle: 25, Mode: 1 }, "Walking out and in did not replace both reliable views.");
        var bobEntry = Projected(bob);
        Require(Angle(bobEntry) == 25 && bobEntry.AnchorTick == second.RecordsTick,
            "The new observer did not start from the current reliable field seed.");
        bob.MinimumAngle = 25;

        Send(3);
        var replacement = Projected(bob);
        Require(replacement.AnchorTick > bobEntry.AnchorTick && replacement.AnchorTick == second.RecordsTick &&
            Angle(replacement) == 25 && !first.TryGetProjectedRecord(AngleKey, out _),
            "Recreating the same key and value did not establish a new reliable anchor.");

        Send(4);
        var reentry = Projected(alice);
        Require(reentry.AnchorTick > firstAnchor && reentry.AnchorTick == first.RecordsTick &&
            alice.Binding.Latest is { Angle: 25, Mode: 1 }, "Reentering the area did not create a fresh seat anchor.");

        Send(5);
        Until(() => IsProjected(alice, 45) && IsProjected(bob, 45), "both observers' new projection", alice, bob);
        var updated = Projected(alice);
        Until(() => first.LatestTick >= updated.Tick + 2 * Interval, "later snapshots after stale-anchor injection", alice, bob);
        Require(updated.AnchorTick == reentry.AnchorTick && Projected(alice).AnchorTick == reentry.AnchorTick &&
            IsProjected(alice, 45) && IsProjected(bob, 45) && alice.Binding.Latest is { Angle: 25, Mode: 5 } &&
            bob.Binding.Latest is { Angle: 25, Mode: 5 },
            "The obsolete anchor changed the new field, or fast updates leaked into the reliable state.");
        alice.CheckRender(updated, 45, 5);

        var epoch = first.Epoch;
        var token = first.CopyResumeToken();
        var oldTick = first.RecordsTick;
        first.Disconnect();
        first.Reconnect();
        Until(() => first.State == ClientState.Active && first.RecordsReady && first.RecordsTick > oldTick,
            "Alice's same-seat reconnect", alice, bob);
        var resumed = Projected(alice);
        Require(first.ActorId == 1 && first.Epoch == epoch && first.CopyResumeToken().SequenceEqual(token) &&
            alice.Binding.Latest is { Angle: 45, Mode: 5 } && resumed.AnchorTick == first.RecordsTick && Angle(resumed) == 45,
            "Reconnecting failed to seed the projected field from a fresh reliable view.");
        Until(() => Projected(alice).Tick > resumed.AnchorTick, "new UDP samples after reconnect", alice, bob);
        Console.WriteLine("GNS record projection verified: independent reliable and UDP updates, loss recovery, " +
            "AOI and same-value reanchoring, stale anchor rejection and reconnect.");

        ActionReceipt Send(byte phase)
        {
            Require(first.TryQueueAction(Trigger, [phase], out var sequence), $"Could not send phase {phase}.");
            Until(() => alice.Receipts.TryGetValue(sequence, out var receipt) && first.LatestTick > receipt.Tick &&
                second.LatestTick > receipt.Tick && alice.Notices.ContainsKey(phase) && bob.Notices.ContainsKey(phase),
                $"phase {phase} receipts, records, snapshots and fenced events", alice, bob);
            var result = alice.Receipts[sequence];
            Require(result.Code == ResultCode.Applied && alice.Notices[phase] == result.Tick && bob.Notices[phase] == result.Tick,
                $"Command result and fenced events disagreed in phase {phase}.");
            return result;
        }
    }

    private static void Until(Func<bool> condition, string operation, params Player[] players)
    {
        var timer = Stopwatch.StartNew();
        while (!condition())
        {
            if (timer.Elapsed > TimeSpan.FromSeconds(5))
                throw new TimeoutException($"Timed out waiting for {operation}.");
            foreach (var player in players)
                player.Pump();
            Thread.Sleep(4);
        }
    }

    private static bool IsProjected(Player player, double expected) =>
        player.Client.TryGetProjectedRecord(AngleKey, out var record) && Angle(record) == expected;

    private static ProjectedRoomRecord Projected(Player player) =>
        player.Client.TryGetProjectedRecord(AngleKey, out var record) ? record :
            throw new InvalidOperationException($"Actor {player.Client.ActorId} did not have a projected field.");

    private static double Angle(ProjectedRoomRecord record) => JsonSerializer.Deserialize<double>(record.Data.Span);

    private sealed class Door
    {
        public double? Angle { get; set; }
        public long? Mode { get; set; }
    }

    private sealed class Player : IDisposable
    {
        internal GameClient Client { get; }
        internal StateBinding<Door> Binding { get; }
        internal Dictionary<ulong, ActionReceipt> Receipts { get; } = [];
        internal Dictionary<int, ulong> Notices { get; } = [];
        internal double MinimumAngle { get; set; }
        private ProjectedRoomRecord? _previousSample;
        private (ProjectedRoomRecord From, ProjectedRoomRecord To)? _lastTransition;

        internal Player(GameClient client)
        {
            Client = client;
            Binding = Schema.Bind<Door>(client, "door");
            Client.RecordProjectionUpdated += CheckProjection;
        }

        private void CheckProjection(ulong tick)
        {
            var accepted = Projected(this);
            Require(accepted.Tick == tick && Angle(accepted) >= MinimumAngle,
                $"Actor {Client.ActorId} accepted a low stale value under an obsolete anchor.");
            if (_previousSample is { } previous && previous.AnchorTick == accepted.AnchorTick && Angle(previous) != Angle(accepted))
                _lastTransition = (previous, accepted);
            _previousSample = accepted;
        }

        internal void Pump()
        {
            Client.Update();
            Require(Client.State is not (ClientState.Disconnected or ClientState.Failed),
                $"Unexpected disconnect for actor {Client.ActorId}: {Client.Error} ({Client.TransportReason}).");
            foreach (var receipt in Client.Results)
                Require(Receipts.TryAdd(receipt.Sequence, receipt), $"Duplicate receipt {receipt.Sequence}.");
            foreach (var notice in Client.Events)
                Require(notice.Kind == AfterRecords && !notice.Unreliable && Client.RecordsTick >= notice.Tick &&
                    Client.Records[PhaseKey].Span[0] == notice.Value && Notices.TryAdd(notice.Value, notice.Tick),
                    $"Actor {Client.ActorId} received an invalid or premature fenced event.");
        }

        internal void CheckProjectionBlend()
        {
            var transition = _lastTransition ?? throw new InvalidOperationException("No real UDP sample transition was observed.");
            var view = new Door();
            Require(Angle(transition.From) == 10 && Angle(transition.To) == 25 &&
                Binding.RenderInto((transition.From.Tick + transition.To.Tick) / 2.0, view) && view.Angle == 17.5,
                "Typed interpolation did not use the ticks of the received UDP samples.");
        }

        internal void CheckRender(ProjectedRoomRecord record, double angle, long mode)
        {
            var view = new Door();
            Require(Binding.RenderInto(record.Tick, view) && view.Angle == angle && view.Mode == mode,
                $"Actor {Client.ActorId} could not render the projected value alongside its reliable field.");
        }

        public void Dispose()
        {
            Client.RecordProjectionUpdated -= CheckProjection;
            Binding.Dispose();
        }
    }

    private static void Require(bool valid, string message)
    {
        if (!valid) throw new InvalidOperationException(message);
    }
}
