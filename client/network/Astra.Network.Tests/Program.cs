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
    var view = timeline.CaptureView();
    Check(view.FromTick == 13 && view.ToTick == 16 && view.Fraction == 21_845,
        "Command view did not retain the same endpoints as rendering.");
    timeline.Advance(12);
    Check(timeline.RenderTick == 14, "Remote render clock went backward.");
    timeline.Advance(30);
    Check(timeline.RenderTick == 18 && timeline.TrySample(1, out sample) && sample.X == 90,
        "Remote extrapolation or reported view tick exceeded its cap.");
    view = timeline.CaptureView();
    Check(view.FromTick == 13 && view.ToTick == 16 && view.ExtrapolationFraction == 2 * 65_536,
        "An extrapolated pose lost its authoritative samples or bounded lead.");
    timeline.Reset(new SnapshotFrame(10, [Actor(0)]));
    timeline.Insert(new SnapshotFrame(16, [Actor(1_000, 1)]));
    timeline.Advance(15);
    Check(timeline.TrySample(1, out sample) && sample.X == 0, "Interpolation crossed a teleport.");
    view = timeline.CaptureView(new SnapshotFrame(16, [Actor(1_000, 1)]), 1);
    Check(view.FromTick == 16 && view.ToTick == 16, "A targeted action used an earlier incarnation of a visible actor.");
    timeline.Advance(16);
    Check(timeline.TrySample(1, out sample) && sample.X == 1_000, "Teleport was not rendered at its tick.");
    timeline.Reset(new SnapshotFrame(10, []));
    var appeared = new SnapshotFrame(13, [Actor(15)]);
    timeline.Insert(appeared);
    timeline.Advance(12);
    Check(!timeline.TrySample(1, out _), "An actor was rendered before entering view.");
    view = timeline.CaptureView(appeared, 1);
    Check(view.FromTick == 13 && view.ToTick == 13, "A targeted action sampled a frame from before its visible target spawned.");
    timeline.Insert(new SnapshotFrame(16, []));
    timeline.Advance(15);
    Check(timeline.TrySample(1, out sample) && sample.X == 15, "Actor did not hold its pose before leaving view.");
    timeline.Advance(16);
    Check(!timeline.TrySample(1, out _), "An actor was rendered after leaving view.");

    var guard = Actor(700) with { Id = 10 };
    timeline.Reset(new SnapshotFrame(10, [Actor(0), guard]));
    var switched = new SnapshotFrame(13, [Actor(0), Actor(0) with { Id = 2 }, guard]);
    timeline.Insert(switched);
    timeline.Advance(11);
    view = timeline.CaptureView(switched, controlledActorId: 2, targetActorId: guard.Id);
    Check(view.FromTick == 13 && view.ToTick == 13, "The first attack after switching referenced a view before the new body existed.");
    view = timeline.CaptureView(switched, controlledActorId: 1, targetActorId: guard.Id);
    Check(view.FromTick == 10 && view.ToTick == 13, "A continuous fight should retain its delayed target view.");

    var wireActor = new Astra.Network.Wire.Actor { Id = 1 };
    var snapshot = new Astra.Network.Wire.Snapshot { Tick = 10, Actors = { wireActor } };
    wireActor.Statuses.Add(new Astra.Network.Wire.ActorStatus { Id = 2, ExpiresAtTick = 12 });
    wireActor.Statuses.Add(new Astra.Network.Wire.ActorStatus { Id = 5 });
    timeline.Reset(SnapshotFrame.FromWire(snapshot));
    wireActor.Statuses.Clear();
    snapshot.Tick = 13;
    timeline.Insert(SnapshotFrame.FromWire(snapshot));
    timeline.Advance(11);
    Check(timeline.TrySample(1, out sample) && sample.State.TryGetStatus(2, out var buff) &&
        buff.IsActiveAt(11) && !buff.IsActiveAt(12) && sample.State.TryGetStatus(5, out var durable) && durable.IsActiveAt(99),
        "The rendered actor did not preserve the authority's active and indefinite statuses.");
    timeline.Advance(13);
    Check(timeline.TrySample(1, out sample) && sample.State.Statuses.IsEmpty, "A removed status survived its authoritative snapshot.");

    var clock = new ServerClock(60, 3, 100, 0);
    clock.Pong(110, 0.1, 0.2);
    var first = clock.Estimate(0.2);
    clock.Pong(106, 0.2, 0.35);
    var second = clock.Estimate(0.35);
    Check(second >= first && clock.JitterSeconds > 0 && clock.RttSeconds > 0.1, "Clock did not smooth RTT.");
    Check(clock.Estimate(60) <= 140, "Clock extrapolated indefinitely in a blackout.");
    Console.WriteLine("Prediction, remote interpolation and clock tests passed.");
}

static void CheckAdvancedNetcode()
{
    var probes = new HeartbeatProbes(TimeSpan.FromSeconds(2));
    probes.Sent(1, 0);
    probes.Sent(2, 0.25);
    probes.Sent(3, 0.5);
    Check(probes.Acknowledge(2, 0.9, out var second) && second == 0.25 &&
        probes.Acknowledge(1, 1.2, out var first) && first == 0 &&
        !probes.Acknowledge(1, 1.3, out _), "A slower or reordered heartbeat was replaced or counted twice.");
    probes.Expire(2.6);
    Check(probes.Statistics == new ProbeStatistics(3, 2, 1, 0) && probes.LastReceived == 1.2 &&
        !probes.Acknowledge(3, 2.61, out _), "Probe expiry or counts were incorrect.");
    probes.Reset();
    Check(probes.Statistics == default && probes.LastReceived is null, "Old probes survived reconnect.");

    var options = new ClientOptions { MaxAdaptiveInterpolationDelay = TimeSpan.FromMilliseconds(50) };
    var timing = new SnapshotTiming(options);
    timing.Reset(60, 10, 0);
    timing.Observe(12, 0.04);
    timing.Observe(15, 0.09);
    timing.Observe(18, 0.34);
    timing.Advance(0.001, 0);
    Check(timing.JitterSeconds > 0.049 && timing.DelaySeconds is > 0.149 and < 0.151,
        "A late snapshot did not increase interpolation delay to its cap.");
    timing.Observe(16, 0.48);
    Check(timing.JitterSeconds is > 0.049 and < 0.051, "A reordered snapshot polluted the arrival estimate.");
    for (var i = 1; i <= 12; i++)
        timing.Observe(18 + 3ul * (ulong)i, 0.34 + 0.05 * i);
    timing.Advance(0.02, 0);
    Check(timing.DelaySeconds is > 0.144 and < 0.146, "Recovered delivery removed the buffer too quickly.");
    timing.Advance(1, 0);
    Check(timing.DelaySeconds is > 0.1 and < 0.105, "Recovered delivery did not shrink the buffer.");
    var fixedDelay = new SnapshotTiming(options with { AdaptInterpolationToJitter = false });
    fixedDelay.Reset(60, 10, 0);
    fixedDelay.Advance(1, 1);
    Check(fixedDelay.DelaySeconds == 0.1, "Fixed delay mode adapted.");

    var door = new SnapshotTimeline<double>(3, extrapolationTicks: 1);
    door.Reset(10, 0);
    Check(door.Insert(14, 90) && door.Insert(12, 45) && !door.Insert(12, 60), "An out-of-order custom state was lost.");
    door.Advance(13);
    Check(door.TrySample(out var angle) && angle.From.State == 45 && angle.To.State == 90 &&
        angle.Fraction == 0.5, "A custom rotational state did not get its interpolation endpoints.");
    door.Advance(100);
    Check(door.RenderTick == 15 && door.TrySample(out angle) && angle.Extrapolated && angle.Fraction == 1.5,
        "A custom timeline sampled beyond its extrapolation budget.");

    var rollback = new RollbackBuffer<(int Charge, ulong LastUse), int>(3, (state, use, tick) =>
        use == 0 ? state : (state.Charge - use, tick));
    rollback.Reset(4, (9, 0));
    rollback.Step(1);
    rollback.Step(2);
    rollback.Step(3);
    Check(rollback.Reconcile(5, (7, 5)) == new RollbackResult(RollbackOutcome.Replayed, 2) &&
        rollback.State == (2, 7ul) && rollback.AuthoritativeTick == 5, "A custom state replayed the wrong app inputs.");
    Check(rollback.Reconcile(5, (99, 0)).Outcome == RollbackOutcome.Ignored && rollback.State == (2, 7ul),
        "An old authoritative frame modified the latest state.");
    for (var i = 0; i < 5; i++)
        rollback.Step(0);
    Check(rollback.Reconcile(6, (5, 6)).Outcome == RollbackOutcome.Resynchronized && rollback.Tick == 6 &&
        rollback.State == (5, 6ul), "A custom timeline reused overwritten input.");
    rollback.Step(1);
    Check(rollback.Reconcile(8, (3, 7)).Outcome == RollbackOutcome.Applied && rollback.Tick == 8,
        "A newer baseline did not advance the prediction tick.");
    Console.WriteLine("Parallel probes, adaptive buffering and custom state rollback tests passed.");
}

static void CheckRealtimeRoom(string address, string schemaPath)
{
    const string schemaPrefix = """{"version":1,"collection":"switches","fields":[""";
    using (var incompatible = new GameClient(new ClientOptions { AllowDirectIp = true }))
    using (StateSchema.Parse(schemaPrefix + """{"name":"angle","type":"string"}]}""").Bind<WrongProjection>(incompatible, "north"))
    {
        incompatible.Connect(address, "realtime", "schema-check"u8);
        var wait = Stopwatch.StartNew();
        while (incompatible.State != ClientState.Failed && wait.Elapsed < TimeSpan.FromSeconds(5))
        {
            incompatible.Update();
            Check(incompatible.State != ClientState.Active, "An incompatible schema entered active state.");
            Thread.Sleep(5);
        }
        Check(incompatible.Error?.Contains("'switches.angle' is 'float64' on the server and 'string' on the client") == true,
            $"Schema incompatibility did not identify the field and types: {incompatible.Error}");
    }
    using var client = new GameClient(new ClientOptions
    {
        AllowDirectIp = true,
        PingInterval = TimeSpan.FromMilliseconds(250),
        ProbeTimeout = TimeSpan.FromMilliseconds(1_600),
        RoomIdleTimeout = TimeSpan.FromMilliseconds(1_900),
        Reconnect = new ReconnectPolicy(),
    });
    var roomKey = new RoomRecordKey("fixture", "switch");
    var snapshots = 0;
    var steps = 0;
    var states = new List<(ulong Tick, bool Baseline, byte Value)>();
    var inputsKey = new RoomRecordKey("fixture", "inputs");
    using var gate = StateSchema.Parse(File.ReadAllText(schemaPath)).Bind<SwitchProjection>(client, "north");
    var angles = new Dictionary<long, ulong>();
    var predictedGate = new RollbackBuffer<double, byte>(128, (angle, _, _) => angle + 10);
    gate.Updated += update =>
    {
        var state = gate.Latest ?? throw new InvalidOperationException("Missing typed switch projection.");
        Check(state.Label == "北门" && state.Angle == state.Uses * 10 && (ulong)state.Uses == update.ConsumedInputSequence,
            "The schema object disagrees with its authoritative input watermark.");
        Check(state.Hint == (state.Uses == 1 ? "hold" : null), "Optional schema field was not removed.");
        if (update.Baseline)
        {
            predictedGate.Reset(update.ConsumedInputSequence, state.Angle);
            foreach (var sample in client.PendingStepInputs)
                predictedGate.Step(sample.Payload.Span[0]);
        }
        else
            predictedGate.Reconcile(update.ConsumedInputSequence, state.Angle);
        angles.TryAdd(state.Uses, update.Tick);
    };
    ulong inputsAtRecord = 0;
    client.PredictionStepped += step =>
    {
        Check(step.Tick == client.PredictedTick, "Prediction hook reported a different timeline.");
        steps++;
    };
    client.AuthorityUpdated += update =>
    {
        if (update.Stream == AuthorityStream.Snapshot)
        {
            Check(update.Tick == client.LatestTick, "Snapshot hook ran before the frame was applied.");
            snapshots++;
        }
        else
        {
            Check(update.Tick == client.RecordsTick, "Record hook ran before the patch was applied.");
            inputsAtRecord = update.ConsumedInputSequence;
            Check(inputsAtRecord == client.Records[inputsKey].Span[0], "Record patch and its consumption watermark disagree.");
            var value = client.Records[roomKey].Span[0];
            if (update.Baseline || states[^1].Value != value)
                states.Add((update.Tick, update.Baseline, value));
        }
    };
    client.Connect(address, "realtime", "player"u8);
    Until(() => client.State == ClientState.Active, "joining the reusable room");
    using var subset = StateSchema.Parse(schemaPrefix + """{"name":"uses","type":"int64"}]}""").Bind<SwitchProjection>(client, "north");
    Check(subset.Latest?.Uses == 0, "An older field subset could not bind after joining.");
    try
    {
        using var missing = StateSchema.Parse(schemaPrefix + """{"name":"missing","type":"string"}]}""").Bind<WrongProjection>(client, "north");
        throw new InvalidOperationException("Missing schema field was silently accepted.");
    }
    catch (InvalidDataException e) when (e.Message.Contains("switches.missing")) { }
    var id = client.ActorId;
    var epoch = client.Epoch;
    var token = client.CopyResumeToken();
    Queue(1);
    Queue(2);
    Queue(3);
    Check(predictedGate.State == 30 && gate.Latest?.Angle == 0, "Typed state was not predicted before the authoritative reply.");
    Until(() => client.LastInputAcknowledged == 3 && inputsAtRecord == 3 && client.PendingStepInputs.IsEmpty,
        "consuming the initial fixed-step input burst");
    var render = new SwitchProjection();
    Check(gate.RenderInto((angles[1] + angles[2]) * 0.5, render) && render.Angle == 15 && render.Uses == 1 && !render.Open &&
        render.Hint == "hold" && gate.RenderInto(angles[2], render) && render.Hint == null,
        "Schema binding did not interpolate the continuous field and hold the discrete field.");

    NativeTransport.SetTestConditions(650, 15, 0);
    var inFlight = 0;
    Until(() => client.Probes.Acknowledged >= 5 && client.RoundTripMilliseconds > 300,
        "receiving heartbeat replies longer than the probe interval", () => inFlight = Math.Max(inFlight, client.Probes.InFlight));
    Check(inFlight >= 3 && client.LastPongAge is { TotalMilliseconds: < 500 } && steps > 0 && snapshots > 1,
        "The client did not retain concurrent probes or continue simulation at high RTT.");
    Console.WriteLine($"Room clock retained {inFlight} in-flight probes at {client.RoundTripMilliseconds:F0} ms smoothed RTT.");
    NativeTransport.SetTestConditions(0, 0, 0);
    var drain = Stopwatch.StartNew();
    Until(() => drain.ElapsedMilliseconds >= 900, "letting delayed outbound packets drain");

    NativeTransport.SetTestConditions(35, 15, 500);
    var firstReply = client.RequestAsync(8, new byte[] { 4 }, TimeSpan.FromSeconds(5));
    var secondReply = client.RequestAsync(8, new byte[] { 9 }, TimeSpan.FromSeconds(5));
    var refused = client.RequestAsync(8, ReadOnlyMemory<byte>.Empty, TimeSpan.FromSeconds(5));
    var expired = client.RequestAsync(8, new byte[] { 6 }, TimeSpan.FromMilliseconds(1));
    Until(() => firstReply.IsCompleted && secondReply.IsCompleted && refused.IsCompleted && expired.IsCompleted &&
        client.PendingActions == 0, "independent registered requests under weak UDP");
    Check(firstReply.Result is { Code: ResultCode.Applied } first && first.Payload.Span.SequenceEqual(new byte[] { 0x5a, 4 }) &&
        secondReply.Result is { Code: ResultCode.Applied } second && second.Payload.Span.SequenceEqual(new byte[] { 0x5a, 9 }) &&
        first.Sequence != second.Sequence, "Registered replies were mixed or lost under weak UDP.");
    Check(refused.Result is { Code: ResultCode.Rejected, Payload.IsEmpty: true }, "Typed validation did not reject malformed payload.");
    Check(expired.Exception?.InnerException is TimeoutException, "SDK request did not time out independently of the room.");
    NativeTransport.SetTestConditions(0, 0, 0);
    var switchReply = client.RequestAsync(7, ReadOnlyMemory<byte>.Empty, TimeSpan.FromSeconds(8));
    Until(() => states.Count >= 2, "authoritative switch change");
    Check(!switchReply.IsCompleted, "The transport fixture did not withhold the first switch reply.");
    Check(states[0].Baseline && states[0].Value == 0 && !states[1].Baseline && states[1].Value == 1 &&
        states[1].Tick > states[0].Tick, "Custom state updates did not carry the authoritative tick.");
    Queue(4);
    Queue(5);
    var staleDuringOutage = client.RequestAsync(8, new byte[] { 11 }, TimeSpan.FromSeconds(8));

    Until(() => client.State == ClientState.Reconnecting, "detecting silent room traffic over an active UDP transport");
    Check(client.RoomTimedOut && client.TransportReason == 0 && client.Probes.Lost != 0,
        $"Room silence was not identified at the application level ({client.State}, transport {client.TransportReason}).");
    var historicalEffects = 0;
    Until(() => client.State == ClientState.Active && !client.IsReconnecting,
        "automatically resuming after application heartbeat timeout", ObserveEffects);
    Until(() => switchReply.IsCompleted && staleDuringOutage.IsCompleted,
        "resolving cached and expired requests on the original seat", ObserveEffects);
    var opened = switchReply.GetAwaiter().GetResult();
    Check(opened.Code == ResultCode.Applied && opened.Payload.Span.SequenceEqual("opened"u8),
        "The cached switch reply did not survive the reconnect.");
    var stale = staleDuringOutage.GetAwaiter().GetResult();
    Check(stale.Code == ResultCode.Expired && stale.Payload.IsEmpty && stale.Sequence == opened.Sequence + 1,
        "The original seat accepted an action that arrived after its authority deadline.");
    Check(!client.RoomTimedOut && client.ActorId == id && client.Epoch == epoch && client.CopyResumeToken().SequenceEqual(token) &&
        states is [_, _, { Baseline: true, Value: 1 }] && client.ReconnectAttempts == 1 && historicalEffects == 0,
        "Automatic reconnect lost the seat or its state, retried unexpectedly, or replayed an old effect.");
    Until(() => client.LastInputAcknowledged == 5 && inputsAtRecord == 5, "confirming inputs consumed during room silence");
    var followUp = client.RequestAsync(8, new byte[] { 10 }, TimeSpan.FromSeconds(5));
    Until(() => followUp.IsCompleted, "processing the next action after automatic recovery");
    Check(followUp.Result is { Code: ResultCode.Applied } afterResume && afterResume.Sequence == stale.Sequence + 1 &&
        afterResume.Payload.Span.SequenceEqual(new byte[] { 0x5a, 10 }), "The resumed seat lost its action sequence.");
    Queue(6);
    client.Reconnect(); // This sample has not been handed to the transport yet.
    Until(() => client.State == ClientState.Active && client.LastInputAcknowledged == 6 && inputsAtRecord == 6,
        "resubmitting a locally queued sample on the same seat");
    Check(client.PendingStepInputs.IsEmpty, "Acknowledged inputs were retained after reconnect.");
    Check(predictedGate.State == 60 && gate.Latest is { Uses: 6, Open: true },
        "Typed prediction and authoritative state did not reconcile across reconnect.");
    Console.WriteLine("Registered weak-UDP requests, automatic same-seat recovery, one cached reply, stale action expiry and input reconciliation passed.");

    void ObserveEffects()
    {
        foreach (var effect in client.Events)
            if (effect.Kind == 7)
                historicalEffects++;
    }

    void Queue(byte index)
    {
        Check(client.TryQueueStepInput(1000ul + index, [index], out var sequence) && sequence == index,
            "Unable to queue consecutive fixed-step samples.");
        predictedGate.Step(index);
    }

    void Until(Func<bool> ready, string operation, Action? observe = null)
    {
        var timer = Stopwatch.StartNew();
        while (!ready())
        {
            if (timer.Elapsed > TimeSpan.FromSeconds(10) || client.State == ClientState.Failed)
                throw new TimeoutException($"{operation}: {client.State} {client.Error}.");
            client.Update();
            observe?.Invoke();
            Thread.Sleep(5);
        }
    }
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
    Check(a.TryRenderLocal(out var first) && a.TickRate == 30 && b.TickRate == 60 &&
        first.State.MoveUnitsPerTick == 160, "Room-specific simulation rates or native movement speed were lost.");
    var epoch = a.Epoch;
    var actorId = a.ActorId;
    var token = a.CopyResumeToken();
    Console.WriteLine($"Joined both rooms over UDP at ticks {a.LatestTick} and {b.LatestTick}.");

    // Predict movement the server cannot receive, then reconcile when snapshots resume.
    NativeTransport.SetTestConditions(0, 0, 10_000);
    var lostBurst = Stopwatch.StartNew();
    Until(() => lostBurst.ElapsedMilliseconds >= 300, "predicting through packet loss", () =>
    {
        a.Update(new MoveDirection(1, 0));
        b.Update();
    });
    NativeTransport.SetTestConditions(40, 25, 1_000);
    Until(() => a.Corrections > 0 && a.ReplayedTicks > 0, "correcting the lost movement burst", Poll);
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
    }, detail: () => $"hit={didHit}, RTT={a.RoundTripMilliseconds:F1} ms, tick={a.LatestTick}, " +
        $"receipts={string.Join(", ", receipts.OrderBy(receipt => receipt.Key))}");
    Check(receipts[buff] == ResultCode.Applied && receipts[attack] == ResultCode.Applied, "Combat did not apply.");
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

    void Until(Func<bool> condition, string name, Action run, int seconds = 10, Func<string>? detail = null)
    {
        var timer = Stopwatch.StartNew();
        while (!condition())
        {
            if (timer.Elapsed.TotalSeconds > seconds)
                throw new TimeoutException($"{name}: client A {a.State} {a.Error}, client B {b.State} {b.Error}. {detail?.Invoke()}");
            run();
            Thread.Sleep(5);
        }
    }
}

static async Task CheckBackendAsync(string origin, string? roomHost, bool platformOnly)
{
    using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(20));
    var stop = timeout.Token;
    using var first = new BackendClient(roomHost ?? origin);
    using var second = new BackendClient(origin);
    var (firstCharacter, firstUsername, firstPassword) = await SignIn(first, "玛琳");
    var (secondCharacter, _, _) = await SignIn(second, "领航员");
    var firstAccount = first.Session!.Id;
    var secondAccount = second.Session!.Id;
    await first.SubmitEventAsync("playtest.open", new Dictionary<string, string> { ["view"] = "lobby" }, stop);
    Check((await first.SearchAccountsAsync("领航员", stop)).Any(account => account.Id == secondAccount) &&
        (await first.FriendCharactersAsync(secondAccount, stop)).Length == 0, "Public search exposed a non-friend's character or missed the player.");
    await first.RequestFriendAsync(secondAccount, stop);
    Check((await second.FriendRequestsAsync(stop)).Single().From == firstAccount, "The request did not reach the other account.");
    await second.AcceptFriendAsync(firstAccount, stop);
    Check((await first.FriendsAsync(stop)).Single().Id == secondAccount &&
        (await first.FriendCharactersAsync(secondAccount, stop)).Single().Id == secondCharacter.Id,
        "The accepted friend or their tradeable character was missing.");
    var sent = await first.SendChatAsync("direct", secondAccount, "结队探索吧", Guid.NewGuid().ToString("N"), stop: stop);
    Check((await second.ChatHistoryAsync("direct", firstAccount, stop: stop)).Single() == sent,
        "The recipient did not retrieve the same direct message.");
    var alert = (await second.NotificationsAsync(true, stop: stop)).Single(item => item.Kind == "direct_message");
    await second.ReadNotificationAsync(alert.Id, stop);
    Check((await second.NotificationsAsync(true, stop: stop)).All(item => item.Id != alert.Id), "The read notification still appeared as unread.");
    await first.DeleteNotificationsAsync([alert.Id], stop);
    Check((await second.NotificationsAsync(false, stop: stop)).Any(item => item.Id == alert.Id),
        "Another account deleted the notification.");
    await second.DeleteNotificationsAsync([alert.Id, alert.Id], stop);
    await second.DeleteNotificationsAsync([alert.Id], stop);
    Check((await second.NotificationsAsync(false, stop: stop)).All(item => item.Id != alert.Id),
        "The recipient's deleted notification is still visible.");

    GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
    var discoveryLabels = roomHost is null ? null : new Dictionary<string, string> { ["purpose"] = $"backend-{Guid.NewGuid():N}" };
    var room = await first.CreateRoomWithLabelsAsync("Godot 客户端联机测试", "arena", false, discoveryLabels, stop);
    if (roomHost is not null)
    {
        Check(room.Node.Api == roomHost && (await second.RoomsAsync(stop)).Any(item => item.Id == room.Id),
            "The lobby did not list the room on the other process.");
        var secondRoom = await first.CreateRoomAsync("负载分配测试", "arena", false, stop);
        Check(secondRoom.Node.Api == origin, "The new room did not use the host with fewer rooms.");
        await first.CloseRoomAsync(secondRoom.Id, stop);
        var hidden = await first.CreateRoomAsync("私密目录测试", "arena", true, stop);
        string[] lookup = [hidden.Id, secondRoom.Id, room.Id, hidden.Id];
        Check((await first.LookupRoomsAsync(lookup, stop)).Select(item => item.Id).SequenceEqual([hidden.Id, room.Id]) &&
            (await second.LookupRoomsAsync(lookup, stop)).Select(item => item.Id).SequenceEqual([room.Id]),
            "Room lookup changed request order, leaked a private room, or returned a deleted room.");
        await first.CloseRoomAsync(hidden.Id, stop);
        var grant = await second.ReserveAsync(room.Id, secondCharacter.Id, stop);
        Check(grant.Room.Node.Udp == room.Node.Udp, "A proxied reservation returned the wrong UDP listener.");
        await second.LeaveAsync(room.Id, secondCharacter.Id, stop);

        var discovered = await second.JoinExistingAsync("arena", secondCharacter.Id, discoveryLabels, stop);
        var retried = await second.JoinOrCreateAsync("arena", secondCharacter.Id, discoveryLabels, stop: stop);
        Check(discovered.Room.Id == room.Id && discovered.Room.Node.Udp == room.Node.Udp,
            "A filtered admission did not reuse the remote room and its UDP endpoint.");
        Check(retried.Ticket == discovered.Ticket && retried.ExpiresAt == discovered.ExpiresAt,
            "Retrying a filtered admission replaced the original reservation.");
        using (var joined = await RoomTestClient.ConnectAsync(second, discovered, TimeSpan.FromSeconds(6), stop))
            await joined.NextSnapshotAsync(stop);
        await second.LeaveAsync(room.Id, secondCharacter.Id, stop);
        Console.WriteLine("Filtered room admission and batch lookup verified across hosts with a working GNS grant.");
    }
    var party = await first.CreatePartyAsync(2, stop);
    await first.InviteAsync(party.Id, second.Session!.Id, stop);
    var invite = (await second.PartyInvitesAsync(stop)).Single();
    await second.AcceptInviteAsync(invite, stop);
    await first.HeartbeatAsync(stop);
    await second.HeartbeatAsync(stop);
    await first.ReadyAsync(party.Id, firstCharacter.Id, true, stop);
    await second.ReadyAsync(party.Id, secondCharacter.Id, true, stop);
    var grantA = (await first.MatchAsync("arena", party.Id, "", room.Id, stop)).Grant
        ?? throw new InvalidOperationException("The leader did not get a matched seat.");
    var grantB = (await second.CurrentMatchAsync(stop)).Grant
        ?? throw new InvalidOperationException("The teammate did not get a matched seat.");

    using var a = new GameClient(new ClientOptions { AllowDirectIp = grantA.Room.Node.DirectIp });
    using var b = new GameClient(new ClientOptions { AllowDirectIp = grantB.Room.Node.DirectIp });
    a.Connect(grantA.Room.Node.Udp, grantA.Room.Id, grantA.GetTicketBytes());
    b.Connect(grantB.Room.Node.Udp, grantB.Room.Id, grantB.GetTicketBytes());
    await WaitForClients();
    Check(a.ActorId != b.ActorId && a.Epoch == b.Epoch, "Managed clients are not in the same room.");
    var firstActor = a.ActorId;
    a.Disconnect();
    a.Reconnect();
    await WaitForClients();
    Check(a.ActorId == firstActor, "Managed client lost its seat on reconnect.");

    const uint dummy = 1U << 31;
    a.TryQueueAction(2, [], out _);
    while (StateOf(a, dummy).Health > 0)
    {
        stop.ThrowIfCancellationRequested();
        Fight(a);
        Fight(b);
        await Task.Delay(5, stop);
    }

    BackendInventory bag;
    do
    {
        stop.ThrowIfCancellationRequested();
        a.Update();
        b.Update();
        bag = await first.InventoryAsync(firstCharacter.Id, stop);
        if (bag.CurrencyBalance("gold") == 0)
            await Task.Delay(80, stop);
    } while (bag.CurrencyBalance("gold") == 0);
    Check(bag.CurrencyBalance("gold") == 25 && bag.Items is [{ Key: "arena-medal", Quantity: 1 }],
        "The arena payout was absent or duplicated.");
    var teammateBag = await second.InventoryAsync(secondCharacter.Id, stop);
    Check(teammateBag.CurrencyBalance("gold") == 25 && teammateBag.Items is [{ Key: "arena-medal", Quantity: 1 }],
        "The co-op payout did not include both players.");
    var trade = await first.OfferTradeAsync(firstCharacter.Id, secondCharacter.Id, bag.Items.Single(), 7,
        Guid.NewGuid().ToString("N"), stop);
    Check((await second.TradesAsync(secondCharacter.Id, stop)).Single().Id == trade.Id, "The buyer did not receive the trade offer.");
    await second.AcceptTradeAsync(trade.Id, stop);
    var sold = await first.InventoryAsync(firstCharacter.Id, stop);
    var bought = await second.InventoryAsync(secondCharacter.Id, stop);
    Check(sold.CurrencyBalance("gold") == 32 && sold.Items.Length == 0 && bought.CurrencyBalance("gold") == 18 &&
        bought.Items is [{ Key: "arena-medal", Quantity: 2 }], "The trade did not exchange assets.");
    var ranks = await second.LeaderboardAsync("arena", stop: stop);
    Check(ranks.Entries.Any(entry => entry.CharacterId == firstCharacter.Id && entry.Wins == 1) &&
        ranks.Entries.Any(entry => entry.CharacterId == secondCharacter.Id && entry.Wins == 1),
        "The co-op players did not appear on the board.");
    var nearby = await second.LeaderboardAroundAsync("arena", secondCharacter.Id, limit: 1, stop: stop);
    Check(nearby.Entries.Single() == ranks.Entries.Single(entry => entry.CharacterId == secondCharacter.Id),
        "The nearby leaderboard did not return the same absolute rank.");
    var matched = await second.LookupLeaderboardAsync("arena", [secondCharacter.Id, firstCharacter.Id, secondCharacter.Id], stop: stop);
    Check(matched.Entries.SequenceEqual(ranks.Entries.Where(entry => entry.CharacterId == firstCharacter.Id || entry.CharacterId == secondCharacter.Id)),
        "Batch leaderboard lookup did not preserve the published absolute ranks.");
    await second.BlockAsync(firstAccount, stop);
    Check((await second.BlocksAsync(stop)).Single().Id == firstAccount &&
        (await first.FriendCharactersAsync(secondAccount, stop)).Length == 0, "Blocking did not end character discovery.");
    await second.UnblockAsync(firstAccount, stop);
    Console.WriteLine("C# friendships, private chat, unread notifications, asset trading and leaderboard verified.");

    await first.LeaveAsync(room.Id, firstCharacter.Id, stop);
    await second.LeaveAsync(room.Id, secondCharacter.Id, stop);
    Check((await second.CurrentMatchAsync(stop)).State == "idle", "An explicitly released seat kept its match ticket.");
    var empty = (await first.RoomsAsync(stop)).Single(item => item.Id == room.Id);
    Check(empty.Connected + empty.Reserved + empty.Reconnecting == 0, "Managed leaves did not release both seats.");
    await first.CloseRoomAsync(room.Id, stop);
    await first.LeavePartyAsync(party.Id, stop);
    Check((await second.PartyAsync(stop))?.LeaderId == second.Session!.Id, "Party leadership did not pass to the remaining member.");
    await second.LeavePartyAsync(party.Id, stop);

    var labels = new Dictionary<string, string> { ["activity"] = Guid.NewGuid().ToString("N") };
    var advertised = await first.CreatePartyWithSettingsAsync(2, new BackendPartySettings("approval", true, labels), stop);
    var partyPage = await second.ListPartiesAsync("approval", labels, minSeats: 1, stop: stop);
    Check(partyPage.Parties is [{ MemberCount: 1, JoinPolicy: "approval" }] && partyPage.Parties[0].Id == advertised.Id,
        "The C# directory failed to find the advertised party and its available seat.");
    var pendingJoin = await second.JoinPartyAsync(advertised.Id, stop);
    var application = pendingJoin.Request ?? throw new InvalidOperationException("The party application receipt was missing.");
    Check(pendingJoin.State == "pending" && (await first.PartyJoinRequestsAsync(advertised.Id, stop)).Single() == application,
        "The two clients did not read the same pending application.");
    await first.ApprovePartyJoinAsync(application, stop);
    Check((await second.PartyAsync(stop)) is { Members.Length: 2 } joinedParty && joinedParty.Id == advertised.Id,
        "Approving a C# application did not add the applicant to the roster.");
    await first.UpdatePartySettingsAsync(advertised.Id, new BackendPartySettings(Listed: false), stop);
    Check((await second.ListPartiesAsync(labels: labels, stop: stop)).Parties.Length == 0,
        "A party hidden by the SDK remained in the directory.");
    await using (var events = second.PartyLiveAsync(stop).GetAsyncEnumerator(stop))
    {
        Check(await events.MoveNextAsync() && events.Current is { Kind: BackendPartyEventKind.Snapshot, Party.Members.Length: 2 },
            "The party stream omitted its authorized roster.");
        byte[] payload = [255, 0, 13, 10];
        await first.SendPartyDataAsync(advertised.Id, -11, payload, stop);
        Check(await events.MoveNextAsync() && events.Current is { Kind: BackendPartyEventKind.Data, Data: { OpCode: -11 } message } &&
            message.SenderAccountId == firstAccount && message.Data.SequenceEqual(payload), "The other node did not relay the exact party data.");
        await first.TransferPartyLeadershipAsync(advertised.Id, secondAccount, stop);
        Check(await events.MoveNextAsync() && events.Current is { Kind: BackendPartyEventKind.Roster, Party.LeaderId: var leader } &&
            leader == secondAccount, "The party roster omitted the leadership change.");
        Check(await events.MoveNextAsync() && events.Current.Kind == BackendPartyEventKind.Leader && events.Current.LeaderId == secondAccount,
            "The new leader event did not reach the C# client.");
        await second.ClosePartyAsync(advertised.Id, stop);
        Check(await events.MoveNextAsync() && events.Current is { Kind: BackendPartyEventKind.Ended, Reason: "closed" },
            "Closing the party did not end the client's membership.");
    }
    Console.WriteLine("C# party discovery, approvals, visibility, party events and relay verified.");

    await first.LogoutAsync(stop);
    await second.LogoutAsync(stop);
    if (roomHost is not null)
        await CheckSavedPosition();
    Console.WriteLine("C# registration, party matching, UDP reconnect, victory settlement and leave passed.");

    async Task CheckSavedPosition()
    {
        // Start at the other API and UDP host with a new login session.
        using var login = new BackendClient(origin);
        await login.LoginAsync(firstUsername, firstPassword, stop);
        var restored = (await login.CharactersAsync(stop)).Single(item => item.Id == firstCharacter.Id);
        Check(restored.Revision > firstCharacter.Revision && restored.Save?.FormatVersion == 1,
            "The departing actor's position did not create a new save revision.");
        var point = restored.Save!.Data.GetProperty("positions").GetProperty("arena");
        var expected = new Position(point.GetProperty("x").GetInt32(), point.GetProperty("z").GetInt32());
        Check(expected != default, "The arena fight did not progress beyond the default spawn.");
        var nextRoom = await login.CreateRoomAsync("角色进度恢复测试", "arena", false, stop);
        var grant = await login.ReserveAsync(nextRoom.Id, restored.Id, stop);
        using var returning = new GameClient(new ClientOptions { AllowDirectIp = grant.Room.Node.DirectIp });
        returning.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes());
        while (returning.State != ClientState.Active)
        {
            stop.ThrowIfCancellationRequested();
            returning.Update();
            Check(returning.State != ClientState.Failed, "The restored character could not enter the arena.");
            await Task.Delay(5, stop);
        }
        var actor = StateOf(returning, returning.ActorId);
        Check(actor.Position == expected && actor.Health == actor.MaxHealth,
            $"Saved position or fresh combat health was not restored: expected {expected}, got {actor}.");
        await login.LeaveAsync(nextRoom.Id, restored.Id, stop);
        await login.CloseRoomAsync(nextRoom.Id, stop);
        await login.LogoutAsync(stop);
        Console.WriteLine("PostgreSQL character position survived logout and entry on another UDP host.");
    }

    static void Fight(GameClient client)
    {
        const uint npc = 1U << 31;
        var player = StateOf(client, client.ActorId);
        var target = StateOf(client, npc);
        var x = target.Position.X - player.Position.X;
        var z = target.Position.Z - player.Position.Z;
        var inRange = (long)x * x + (long)z * z <= 650L * 650L;
        if (inRange && client.PendingActions == 0 && player.Health > 0 &&
            player.AttackImpactTick == 0 && player.AttackReadyTick <= client.LatestTick)
            client.TryQueueAction(1, [], out _);
        var movement = inRange ? default : new MoveDirection(Math.Sign(x), Math.Sign(z));
        client.Update(movement);
    }

    async Task<(BackendCharacter Character, string Username, string Password)> SignIn(BackendClient backend, string name)
    {
        var username = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await backend.RegisterAsync(username, name, password, stop: stop);
        await backend.LoginAsync(username, password, stop);
        if (platformOnly)
            return (await backend.CreateCharacterAsync(name, "vanguard", stop), username, password);
        var character = (await backend.CharactersAsync(stop)).Single();
        Check(character.Revision == 1 && (await backend.PlayerSaveAsync(stop)).ProtagonistId == character.Id,
            "The initialized protagonist was absent from the account.");
        return (character, username, password);
    }

    async Task WaitForClients()
    {
        while (a.State != ClientState.Active || b.State != ClientState.Active)
        {
            stop.ThrowIfCancellationRequested();
            a.Update();
            b.Update();
            Check(a.State != ClientState.Failed && b.State != ClientState.Failed, "A managed UDP join failed.");
            await Task.Delay(5, stop);
        }
    }
}

static async Task CheckCertifiedAsync(string origin, string workerOrigin)
{
    using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(35));
    var stop = timeout.Token;
    using var entry = new BackendClient(origin);
    using var worker = new BackendClient(workerOrigin);
    var username = Guid.NewGuid().ToString("N");
    var password = Guid.NewGuid().ToString("N");
    await entry.RegisterAsync(username, "证书测试", password, stop: stop);
    await entry.LoginAsync(username, password, stop);
    await worker.LoginAsync(username, password, stop);
    var character = (await entry.CharactersAsync(stop)).Single();
    var room = await worker.CreateRoomAsync("签名 UDP", "expedition", false, stop);
    var grant = await entry.ReserveAsync(room.Id, character.Id, stop);
    Check(!grant.Room.Node.DirectIp && grant.Room.Node.Api == workerOrigin &&
        grant.Room.Node.UdpIdentity is { Length: > 0 }, "The routed grant was missing the UDP host identity.");
    var host = grant.Room.Node;
    GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
    try
    {
        await Reject(new ClientOptions { AllowDirectIp = true, JoinTimeout = TimeSpan.FromSeconds(2) });
        GameClient.ResetUdpCredentials();

        await entry.PrepareUdpAsync(host with { Id = "secure-entry" }, stop);
        await Reject(new ClientOptions { ExpectedUdpHost = host.UdpIdentity, JoinTimeout = TimeSpan.FromSeconds(2) });
        GameClient.ResetUdpCredentials();

        await entry.PrepareUdpAsync(host, stop);
        await Reject(new ClientOptions { ExpectedUdpHost = "astra-h-00000000000000000000", JoinTimeout = TimeSpan.FromSeconds(2) }, 2002);
        var preparations = 0;
        using var trusted = new GameClient(new ClientOptions
        {
            ExpectedUdpHost = host.UdpIdentity, RoomIdleTimeout = TimeSpan.Zero, Reconnect = new ReconnectPolicy(),
        }, prepareReconnect: async cancellation =>
        {
            await entry.PrepareUdpAsync(host, cancellation);
            Interlocked.Increment(ref preparations);
        });
        trusted.Connect(host.Udp, room.Id, grant.GetTicketBytes());
        await FinishHandshake(trusted);
        Check(trusted.State == ClientState.Active, $"The signed join failed: {trusted.Error}, UDP {trusted.TransportReason}.");
        var actor = trusted.ActorId;
        var epoch = trusted.Epoch;
        NativeTransport.SetTestConditions(0, 0, 10_000);
        try
        {
            while (trusted.State == ClientState.Active)
            {
                trusted.Update();
                await Task.Delay(5, stop);
            }
            Check(trusted.IsReconnecting, $"Signed transport loss ended the seat: {trusted.Error}.");
        }
        finally { NativeTransport.SetTestConditions(0, 0, 0); }
        while (trusted.IsReconnecting)
        {
            trusted.Update();
            await Task.Delay(5, stop);
        }
        Check(trusted.State == ClientState.Active && trusted.ActorId == actor && trusted.Epoch == epoch &&
            preparations > 0 && preparations == trusted.ReconnectAttempts,
            $"Signed automatic recovery did not renew credentials and restore the seat: {trusted.Error}.");
        await entry.LeaveAsync(room.Id, character.Id, stop);
        Console.WriteLine("Signed GNS join, credential renewal and automatic same-seat recovery passed. Invalid transport credentials were rejected.");
    }
    finally { GameClient.ResetUdpCredentials(); }

    async Task Reject(ClientOptions options, int? reason = null)
    {
        using var client = new GameClient(options);
        client.Connect(host.Udp, room.Id, grant.GetTicketBytes());
        await FinishHandshake(client);
        Check(client.State is ClientState.Failed or ClientState.Disconnected && client.ServerFailure is null &&
            (reason is null || client.TransportReason == reason), $"An invalid UDP peer was not rejected at transport: {client.State}, UDP {client.TransportReason}.");
    }

    async Task FinishHandshake(GameClient client)
    {
        while (client.State is ClientState.Connecting or ClientState.Joining)
        {
            client.Update();
            await Task.Delay(5, stop);
        }
    }
}

if (args.Length > 0 && args[0] == "room-load")
{
    await RoomLoad.RunAsync(args);
    return;
}
if (args.Length > 0 && args[0] == "expedition-mixed-soak")
{
    await ExplorationChecks.RunMixedSoakAsync(args);
    return;
}

CheckTimelines();
CheckAdvancedNetcode();
await RoomLobbyChecks.RunAsync();
ExpeditionProjectileCodecChecks.Run();
CollisionPredictionChecks.Run();
RecordAssemblyChecks.Run();
StateGraphChecks.Run();
EventBarrierChecks.Run();
ReconnectPolicyChecks.Run();
if (args.Length == 2 && args[0] == "udp")
    CheckUdp(args[1]);
if (args.Length == 3 && args[0] == "realtime")
    CheckRealtimeRoom(args[1], args[2]);
if (args.Length == 2 && args[0] == "reconnect-termination")
    AutoReconnectChecks.Run(args[1]);
if (args.Length == 2 && args[0] == "regional-doors")
    RegionalDoors.Run(args[1]);
if (args.Length == 2 && args[0] == "targeted-events")
    TargetedEvents.Run(args[1]);
if (args.Length == 2 && args[0] == "record-cadence")
    RecordCadenceChecks.Run(args[1]);
if (args.Length == 2 && args[0] == "event-delivery")
    EventDeliveryChecks.Run(args[1]);
if (args.Length == 6 && args[0] == "room-authority")
    RoomAuthorityChecks.Run(args[1], args[2..]);
if (args.Length == 2 && args[0] == "record-projection")
    RecordProjectionChecks.Run(args[1]);
if (args.Length == 2 && args[0] == "large-snapshots")
    LargeSnapshotChecks.Run(args[1]);
if (args.Length == 3 && args[0] == "degraded-link")
    DegradedLinkChecks.Run(args[1], args[2]);
if (args.Length == 1 && args[0] == "production-arena-recovery")
    ProductionArenaRecoveryChecks.Run();
if (args.Length == 1 && args[0] == "personal-world-recovery")
    await PersonalWorldRecoveryChecks.RunAsync();
if (args.Length == 1 && args[0] == "personal-puzzle")
    await PersonalPuzzleChecks.RunAsync();
if (args.Length == 3 && args[0] == "checkpoint-reconnect")
    CheckpointReconnectChecks.Run(args[1], args[2]);
if (args.Length == 2 && args[0] == "room-predictions")
    RoomPredictionChecks.Run(args[1]);
if (args.Length == 2 && args[0] == "nine-cells")
    NineCellNeighborhood.Run(args[1]);
if (args.Length == 2 && args[0] == "hot-objects")
    HotObjectCombat.Run(args[1]);
if (args.Length is 2 or 3 && (args[0] is "backend" or "backend-platform"))
    await CheckBackendAsync(args[1], args.Length == 3 ? args[2] : null, args[0] == "backend-platform");
if (args.Length == 3 && args[0] == "certified")
    await CheckCertifiedAsync(args[1], args[2]);
if (args.Length == 2 && args[0] == "expedition-seam")
    await ExplorationChecks.RunSeamPursuitAsync(args[1]);
if (args.Length == 2 && args[0] == "skyway")
    await SpatialChecks.RunAsync(args[1]);
if (args.Length is 3 or 4 && args[0] == "exploration")
    await ExplorationChecks.RunAsync(args[1], args[2], args.Length == 4 && args[3] == "dense-map");
if (args.Length == 2 && args[0] == "drop-journal")
    await ExplorationChecks.RecoverDropsAsync(args[1]);
if (args.Length == 4 && args[0] == "expedition-soak")
    await ExpeditionSoak.RunAsync(args[1], args[2], int.Parse(args[3]));
if (args.Length == 4 && args[0] == "expedition-profile")
    await ExpeditionSoak.RunAsync(args[1], args[2], int.Parse(args[3]), profile: true);
if (args.Length == 1 && args[0] is ("host-failover" or "host-failover-listing"))
    await HostFailoverChecks.RunAsync(checkListing: args[0] == "host-failover-listing");
if (args.Length == 1 && args[0] == "shared-room-grants")
    await HostFailoverChecks.CheckGrantsAsync();
if (args.Length == 4 && args[0] == "farm-plant")
    await FarmChecks.PlantAsync(args[1], args[2], args[3]);
if (args.Length == 4 && args[0] == "farm-restore")
    await FarmChecks.RestoreAsync(args[1], args[2], long.Parse(args[3], System.Globalization.CultureInfo.InvariantCulture));
if (args.Length == 3 && args[0] == "live")
    await LiveChecks.RunAsync(args[1], args[2]);
if (args.Length == 1 && args[0] == "realtime-stream")
    await RealtimeStreamChecks.RunAsync();
if (args.Length == 1 && args[0] == "chat-delivery")
    await ChatDeliveryChecks.RunAsync();
if (args.Length == 1 && args[0] == "business-notifications")
    await BusinessNotificationChecks.RunAsync();
if (args.Length == 3 && args[0] == "match-confirmation")
    await MatchConfirmationChecks.RunAsync(args[1], args[2]);
if (args.Length == 2 && args[0] == "room-fixture")
    await RoomFixtureChecks.RunAsync(args[1]);
if (args.Length == 3 && args[0] == "room-membership")
    await RoomMembershipChecks.RunAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "config-live")
    await ConfigLiveChecks.RunAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "guild-members")
    await GuildRosterChecks.RunAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "guild-applications")
    await GuildApplicationChecks.RunAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "social-directory")
    await SocialDirectoryChecks.RunAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "guest-account")
    await GuestAccountChecks.RunAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "account-data")
    await AccountDataChecks.RunAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "account-profile")
    await AccountProfileChecks.RunAsync(args[1], args[2]);
if (args.Length == 2 && args[0] == "gameplay-config")
    await GameplayRuleChecks.RunAsync(args[1]);
if (args.Length == 8 && args[0] == "scoreboard-window")
    await ScoreboardWindowChecks.RunAsync(args[1], args[2], args[3], args[4], args[5], args[6], args[7]);
if (args.Length == 5 && args[0] == "scoreboard-calendar")
    await ScoreboardWindowChecks.RunCalendarAsync(args[1], args[2], args[3], args[4]);
if (args.Length == 7 && args[0] == "tournament-series")
    await TournamentSeriesChecks.RunAsync(args[1], args[2], args[3], args[4], args[5], args[6]);
