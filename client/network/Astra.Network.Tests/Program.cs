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

static async Task CheckBackendAsync(string origin, string? roomHost)
{
    using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(20));
    var stop = timeout.Token;
    using var first = new BackendClient(roomHost ?? origin);
    using var second = new BackendClient(origin);
    var (firstCharacter, firstEmail, firstPassword) = await SignIn(first, "玛琳");
    var (secondCharacter, _, _) = await SignIn(second, "领航员");
    var firstAccount = first.Session!.Id;
    var secondAccount = second.Session!.Id;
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

    var room = await first.CreateRoomAsync("Godot 客户端联机测试", "arena", false, stop);
    if (roomHost is not null)
    {
        Check(room.Node.Api == roomHost && (await second.RoomsAsync(stop)).Any(item => item.Id == room.Id),
            "The lobby did not list the room on the other process.");
        var secondRoom = await first.CreateRoomAsync("负载分配测试", "arena", false, stop);
        Check(secondRoom.Node.Api == origin, "The new room did not use the host with fewer rooms.");
        await first.CloseRoomAsync(secondRoom.Id, stop);
        var grant = await second.ReserveAsync(room.Id, secondCharacter.Id, stop);
        Check(grant.Room.Node.Udp == room.Node.Udp, "A proxied reservation returned the wrong UDP listener.");
        await second.LeaveAsync(room.Id, secondCharacter.Id, stop);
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

    GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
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
        if (bag.Gold == 0)
            await Task.Delay(80, stop);
    } while (bag.Gold == 0);
    Check(bag.Gold == 25 && bag.Items is [{ Key: "arena-medal", Quantity: 1 }],
        "The arena payout was absent or duplicated.");
    var teammateBag = await second.InventoryAsync(secondCharacter.Id, stop);
    Check(teammateBag.Gold == 25 && teammateBag.Items is [{ Key: "arena-medal", Quantity: 1 }],
        "The co-op payout did not include both players.");
    var trade = await first.OfferTradeAsync(firstCharacter.Id, secondCharacter.Id, bag.Items.Single(), 7,
        Guid.NewGuid().ToString("N"), stop);
    Check((await second.TradesAsync(secondCharacter.Id, stop)).Single().Id == trade.Id, "The buyer did not receive the trade offer.");
    await second.AcceptTradeAsync(trade.Id, stop);
    var sold = await first.InventoryAsync(firstCharacter.Id, stop);
    var bought = await second.InventoryAsync(secondCharacter.Id, stop);
    Check(sold.Gold == 32 && sold.Items.Length == 0 && bought.Gold == 18 &&
        bought.Items is [{ Key: "arena-medal", Quantity: 2 }], "The trade did not exchange assets.");
    var ranks = await second.LeaderboardAsync("arena", stop: stop);
    Check(ranks.Entries.Any(entry => entry.CharacterId == firstCharacter.Id && entry.Wins == 1) &&
        ranks.Entries.Any(entry => entry.CharacterId == secondCharacter.Id && entry.Wins == 1),
        "The co-op players did not appear on the board.");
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
    await first.LogoutAsync(stop);
    await second.LogoutAsync(stop);
    if (roomHost is not null)
        await CheckSavedPosition();
    Console.WriteLine("C# registration, party matching, UDP reconnect, victory settlement and leave passed.");

    async Task CheckSavedPosition()
    {
        // Start at the other API and UDP host with a new login session.
        using var login = new BackendClient(origin);
        await login.LoginAsync(firstEmail, firstPassword, stop);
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
        Console.WriteLine("MySQL character position survived logout and entry on another UDP host.");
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

    async Task<(BackendCharacter Character, string Email, string Password)> SignIn(BackendClient backend, string name)
    {
        var email = $"{Guid.NewGuid():N}@example.test";
        var password = Guid.NewGuid().ToString("N");
        await backend.RegisterAsync(email, name, password, stop);
        await backend.LoginAsync(email, password, stop);
        var template = (await backend.TemplatesAsync(stop)).Single();
        var character = await backend.CreateCharacterAsync(name, template.Key, stop);
        Check((await backend.CharactersAsync(stop)).Any(item => item.Id == character.Id && item.Revision == 1),
            "The created character was absent from the account.");
        return (character, email, password);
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
    using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(25));
    var stop = timeout.Token;
    using var entry = new BackendClient(origin);
    using var worker = new BackendClient(workerOrigin);
    var email = $"{Guid.NewGuid():N}@example.test";
    var password = Guid.NewGuid().ToString("N");
    await entry.RegisterAsync(email, "证书测试", password, stop);
    await entry.LoginAsync(email, password, stop);
    await worker.LoginAsync(email, password, stop);
    var character = await entry.CreateCharacterAsync("证书测试", "vanguard", stop);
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
        await Reject(new ClientOptions { ExpectedUdpHost = "astra-h-00000000000000000000", JoinTimeout = TimeSpan.FromSeconds(2) }, 4002);
        using var trusted = new GameClient(new ClientOptions { ExpectedUdpHost = host.UdpIdentity });
        trusted.Connect(host.Udp, room.Id, grant.GetTicketBytes());
        await FinishHandshake(trusted);
        Check(trusted.State == ClientState.Active, $"The signed join failed: {trusted.Error}, UDP {trusted.TransportReason}.");
        var actor = trusted.ActorId;
        await entry.PrepareUdpAsync(host, stop);
        trusted.Reconnect();
        await FinishHandshake(trusted);
        Check(trusted.State == ClientState.Active && trusted.ActorId == actor, "The signed reconnect did not restore the seat.");
        await entry.LeaveAsync(room.Id, character.Id, stop);
        Console.WriteLine("Signed GNS join and reconnect passed. Unsigned clients, a different authority and the wrong host identity were rejected.");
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

CheckTimelines();
if (args.Length == 2 && args[0] == "udp")
    CheckUdp(args[1]);
if (args.Length is 2 or 3 && args[0] == "backend")
    await CheckBackendAsync(args[1], args.Length == 3 ? args[2] : null);
if (args.Length == 3 && args[0] == "certified")
    await CheckCertifiedAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "exploration")
    await ExplorationChecks.RunAsync(args[1], args[2]);
if (args.Length == 4 && args[0] == "farm-plant")
    await FarmChecks.PlantAsync(args[1], args[2], args[3]);
if (args.Length == 3 && args[0] == "farm-restore")
    await FarmChecks.RestoreAsync(args[1], args[2]);
if (args.Length == 3 && args[0] == "live")
    await LiveChecks.RunAsync(args[1], args[2]);
