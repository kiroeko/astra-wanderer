using System.Diagnostics;
using Astra.Network;
using FailureCode = Astra.Network.Wire.FailureCode;
using ResultCode = Astra.Network.Wire.ResultCode;

static void Check(bool condition, string message)
{
    if (!condition)
        throw new InvalidOperationException(message);
}

static ActorState Actor(int x, uint revision = 0) =>
    new(1, new Position(x, 0), 0, revision, 10, 100, 100, 0, 0, 0);

static void CheckTimelines()
{
    var options = new ClientOptions { SnapDistance = 100, PredictionHistoryTicks = 8 };
    var prediction = new MovementPredictor(options, (actor, input) =>
        new Position(actor.Position.X + input.X * actor.MoveUnitsPerTick, actor.Position.Z));
    prediction.Reset(10, Actor(0));
    prediction.Step(new MoveDirection(1, 0));
    prediction.Step(new MoveDirection(1, 0));
    prediction.Step(new MoveDirection(-1, 0));
    prediction.Reconcile(11, Actor(5));
    Check(prediction.Tick == 13 && prediction.ReplayedTicks == 2, "Incorrect rollback window.");
    Check(prediction.Render.State.Position.X == 5 && prediction.Render.X == 10,
        "Rollback did not preserve visual continuity.");
    prediction.Decay(options.CorrectionHalfLife.TotalSeconds);
    Check(prediction.Render.X == 7.5, "Incorrect correction half-life.");
    prediction.Reconcile(13, Actor(1_000));
    Check(prediction.Render.X == 1_000, "Large correction was not snapped.");
    prediction.Step(new MoveDirection(1, 0));
    prediction.Reconcile(13, Actor(1_001, 1));
    Check(prediction.Tick == 13 && prediction.Render.X == 1_001, "Teleport replayed stale inputs.");
    for (var i = 0; i < 10; i++)
        prediction.Step(new MoveDirection(1, 0));
    prediction.Reconcile(14, Actor(1_011, 1));
    Check(prediction.Tick == 14 && prediction.Render.X == 1_011, "Truncated history replayed missing input.");

    var timeline = new RemoteTimeline(4, 2);
    timeline.Reset(new SnapshotFrame(10, [Actor(0)]));
    timeline.Insert(new SnapshotFrame(16, [Actor(60)]));
    timeline.Insert(new SnapshotFrame(13, [Actor(15)]));
    timeline.Advance(14);
    Check(timeline.TrySample(1, out var sample) && sample.X == 30, "Out-of-order snapshot was lost.");
    timeline.Advance(12);
    Check(timeline.RenderTick == 14, "Remote render clock went backward.");
    timeline.Advance(30);
    Check(timeline.RenderTick == 18 && timeline.TrySample(1, out sample) && sample.X == 90,
        "Remote extrapolation or reported view tick exceeded its cap.");
    timeline.Reset(new SnapshotFrame(10, [Actor(0)]));
    timeline.Insert(new SnapshotFrame(16, [Actor(1_000, 1)]));
    timeline.Advance(15);
    Check(timeline.TrySample(1, out sample) && sample.X == 0, "Interpolation crossed a teleport.");
    timeline.Advance(16);
    Check(timeline.TrySample(1, out sample) && sample.X == 1_000, "Teleport was not rendered at its tick.");

    var clock = new ServerClock(60, 3, 100, 0);
    clock.Pong(110, 0.1, 0.2);
    var first = clock.Estimate(0.2);
    clock.Pong(106, 0.2, 0.35);
    var second = clock.Estimate(0.35);
    Check(second >= first && clock.JitterSeconds > 0 && clock.RttSeconds > 0.1, "Clock did not smooth RTT.");
    Check(clock.Estimate(60) <= 140, "Clock extrapolated indefinitely in a blackout.");
    Console.WriteLine("Prediction, remote interpolation and clock tests passed.");
}

static ActorState StateOf(GameClient client, uint id)
{
    foreach (var actor in client.LatestActors)
        if (actor.Id == id)
            return actor;
    throw new InvalidOperationException($"Actor {id} missing at tick {client.LatestTick}.");
}

static void CheckUdp(string address)
{
    var options = new ClientOptions
    {
        AllowDirectIp = true,
        PingInterval = TimeSpan.FromMilliseconds(350),
        PredictionLeadTicks = 4,
    };
    const uint npc = 1U << 31;
    using var a = new GameClient(options);
    using var b = new GameClient(options);
    using (var denied = new GameClient(options))
    {
        denied.Connect(address, "arena-a", "bad-ticket"u8);
        Until(() => denied.State is ClientState.Failed or ClientState.Disconnected, "join rejection",
            () => denied.Update());
        Check(denied.ServerFailure == FailureCode.Unauthorized,
            $"Invalid ticket reply was {denied.State}, {denied.ServerFailure}, reason {denied.TransportReason}.");
    }
    a.Connect(address, "arena-a", "player"u8);
    b.Connect(address, "arena-b", "player"u8);
    Until(() => a.State == ClientState.Active && b.State == ClientState.Active, "both room baselines", Poll);
    Check(a.ActorId == b.ActorId && a.Epoch != b.Epoch, "Independent rooms had conflicting identities.");
    Check(a.TryRenderLocal(out var first) && first.State.MoveUnitsPerTick == 80, "Native movement data missing.");
    var epoch = a.Epoch;
    var actorId = a.ActorId;
    var token = a.CopyResumeToken();
    Console.WriteLine($"Joined both rooms over UDP at ticks {a.LatestTick} and {b.LatestTick}.");

    NativeTransport.SetTestConditions(40, 25, 1_000);
    Until(() => Math.Abs(Distance()) <= 650, "movement into melee range", () =>
    {
        a.Update(new MoveDirection(Math.Sign(Distance()), 0));
        b.Update();
        Check(a.State == ClientState.Active, $"Moving client failed: {a.State} {a.Error}");
    });
    var settled = Stopwatch.StartNew();
    Until(() => settled.ElapsedMilliseconds >= 180, "releasing movement", Poll);
    var start = StateOf(a, a.ActorId).Position;
    Check(start.X > first.State.Position.X && a.LastMoveAcknowledged > 0, "Authoritative input acknowledgement missing.");
    Check(a.TryQueueAction(2, [], out var buff), "Cannot queue the attack buff.");
    Check(a.TryQueueAction(1, [], out var attack), "Cannot queue melee.");
    var receipts = new Dictionary<ulong, ResultCode>();
    var didHit = false;
    var lastRenderTick = a.RemoteRenderTick;
    Until(() => didHit && receipts.Count >= 2 && a.RoundTripMilliseconds > 45, "weak-network combat and heartbeat", () =>
    {
        Poll();
        Check(a.RemoteRenderTick >= lastRenderTick, "Remote interpolation rewound.");
        lastRenderTick = a.RemoteRenderTick;
        foreach (var receipt in a.Results)
            receipts.Add(receipt.Sequence, receipt.Code);
        foreach (var item in a.Events)
            didHit |= item.Kind == 2 && item.Source == a.ActorId && item.Target == npc && item.Value == 15;
    });
    Check(receipts[buff] == ResultCode.Applied && receipts[attack] == ResultCode.Applied, "Combat did not apply.");
    Check(a.ReplayedTicks != 0 && a.Corrections != 0, "Weak-network movement did not exercise reconciliation.");
    Check(a.TryRenderRemote(npc, out _), "Remote actor could not be sampled.");
    Check(StateOf(b, b.ActorId).Position.X == 0 && StateOf(b, npc).Health == 50,
        "Combat or movement crossed room boundaries.");
    Console.WriteLine($"Weak UDP: {a.RoundTripMilliseconds:F0} ms RTT, {a.JitterMilliseconds:F0} ms jitter, " +
        $"{a.Corrections} corrections, {a.ReplayedTicks} replayed ticks.");

    // Give the server an action while the client deliberately leaves its reply unread.
    NativeTransport.SetTestConditions(0, 0, 0);
    Check(a.TryQueueAction(2, [], out var retry), "Cannot queue the reconnect test action.");
    a.Update();
    var waiting = Stopwatch.StartNew();
    Until(() => waiting.ElapsedMilliseconds >= 240, "unread acknowledgement", () => b.Update());
    Check(a.PendingActions == 1, "The test consumed the acknowledgement before reconnecting.");
    a.Reconnect();
    var retried = 0;
    Until(() => a.State == ClientState.Active && a.PendingActions == 0 && retried != 0,
        "reliable action replay after reconnect", () =>
    {
        Poll();
        foreach (var receipt in a.Results)
            if (receipt.Sequence == retry && receipt.Code == ResultCode.Applied)
                retried++;
    });
    Check(retried == 1 && a.ActorId == actorId && a.Epoch == epoch && a.CopyResumeToken().SequenceEqual(token),
        "Seat or action identity changed after reconnect.");

    NativeTransport.SetTestConditions(0, 0, 10_000);
    Until(() => a.State == ClientState.Disconnected, "transport heartbeat timeout", Poll, 14);
    NativeTransport.SetTestConditions(0, 0, 0);
    a.Reconnect();
    Until(() => a.State == ClientState.Active, "rejoining after heartbeat timeout", () => a.Update());
    Check(a.ActorId == actorId && a.Epoch == epoch, "Heartbeat timeout lost the seat.");
    Console.WriteLine("UDP combat, authorization, room isolation and both reconnect paths passed.");

    int Distance() => StateOf(a, npc).Position.X - StateOf(a, a.ActorId).Position.X;

    void Poll()
    {
        a.Update();
        b.Update();
    }

    void Until(Func<bool> condition, string name, Action run, int seconds = 10)
    {
        var timer = Stopwatch.StartNew();
        while (!condition())
        {
            if (timer.Elapsed.TotalSeconds > seconds)
                throw new TimeoutException($"{name}: client A {a.State} {a.Error}, client B {b.State} {b.Error}.");
            run();
            Thread.Sleep(5);
        }
    }
}

CheckTimelines();
if (args.Length == 2 && args[0] == "udp")
    CheckUdp(args[1]);
