using System.Buffers.Binary;
using System.Text.Json;
using Astra.Network;

internal static partial class ExplorationChecks
{
    private const uint Guard = 1U << 31;

    internal static async Task RunAsync(string entrance, string host, bool denseMap = false)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(32));
        var stop = timeout.Token;
        using var first = new BackendClient(host);
        using var second = new BackendClient(entrance);
        using var visitor = new BackendClient(entrance);
        var players = JsonSerializer.Deserialize<SeamPlayer[]>(Console.ReadLine()!, new JsonSerializerOptions(JsonSerializerDefaults.Web))!;
        var a = await LoginExplorer(first, players[0], stop);
        var b = await LoginExplorer(second, players[1], stop);
        var c = await LoginExplorer(visitor, players[2], stop);
        var forest = await first.CreateRoomAsync("林地协作验收", "expedition", false, stop);
        Require(forest.Node.Api == host, "The test forest did not start on the other HTTP host.");

        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var grantA = await first.ReserveAsync(forest.Id, a.Id, stop);
        var grantB = await second.ReserveAsync(forest.Id, b.Id, stop);
        var forestMap = grantA.Map ?? throw new InvalidOperationException("The join omitted the configured map.");
        var forwardedMap = grantB.Map ?? throw new InvalidOperationException("The forwarded join omitted the configured map.");
        var localSkills = forestMap.RangedSkills;
        var forwardedSkills = forwardedMap.RangedSkills;
        var sameSkills = localSkills is null
            ? forwardedSkills is null
            : forwardedSkills is not null && localSkills.Count == forwardedSkills.Count &&
              localSkills.All(pair => forwardedSkills.TryGetValue(pair.Key, out var skill) && skill == pair.Value);
        Require((forwardedMap with { RangedSkills = null }) == (forestMap with { RangedSkills = null }) &&
            forestMap.Revision.Length == 64 && sameSkills,
            "The local and forwarded grants did not identify the same map revision.");
        var local = await first.FetchMapCollisionAsync(forestMap, new(-1, -1), stop);
        var forwarded = await second.FetchMapCollisionAsync(forestMap, new(-1, -1), stop);
        Require(local.Length > 0 && local.SequenceEqual(forwarded), "Both entry points must serve identical collision pages.");
        await ExpectCode("not_found", () => second.FetchMapCollisionAsync(forestMap with { Revision = new string('0', 64) }, new(-1, -1), stop));
        if (denseMap)
        {
            // This single distant cell contains more collision than a former
            // full grant could transport, independently of all other terrain.
            var dense = await second.FetchMapCollisionAsync(forestMap, new(2, 1), stop);
            Require(dense.Length == 1500 && dense.Select((blocker, index) =>
            {
                var x = 18_300 + index % 50 * 8;
                var z = 13_600 + index / 50 * 8;
                return blocker.Id == dense[0].Id + (uint)index && blocker.Mechanism is null &&
                    blocker.Bounds == new BackendMapRect(new(x, z), new(x + 2, z + 2));
            }).All(matches => matches),
                "The dense collision cell was not reconstructed across all pages.");
        }
        using var playerA = Dial(first, grantA);
        using var playerB = Dial(second, grantB);
        await DriveUntil(() => Active(playerA, playerB) && playerA.RecordsReady, () => Update(playerA, playerB), stop);
        var door = playerA.ReadVisiblePortals().Single();
        await ExpectCode("interaction_out_of_range", () =>
            second.TraverseAsync(forest.Id, b.Id, door.Key, "far-portal", stop));

        var trail = forestMap.Camp with { X = forestMap.Camp.X + 1200 };
        await DriveUntil(() => At(playerA, trail, 120) && At(playerB, trail, 120),
            () => { MoveTo(playerA, trail, 120); MoveTo(playerB, trail, 120); }, stop);
        await DriveUntil(() => Actor(playerA, playerA.ActorId) is { } left && Actor(playerB, playerB.ActorId) is { } right &&
            (left.Health < left.MaxHealth || right.Health < right.MaxHealth), () => Update(playerA, playerB), stop);
        await DriveUntil(() => Actor(playerA, Guard) is { Health: 0 },
            () => { AttackGuard(playerA); AttackGuard(playerB); }, stop);
        await CheckBuffResume(playerA, playerB, stop);
        var lootA = await FindDrop(first, forest.Id, a.Id, playerA, playerB, stop);
        var lootB = await FindDrop(second, forest.Id, b.Id, playerA, playerB, stop);
        Require(lootA.Id != lootB.Id && lootA.Position == lootB.Position, "Both contributors must have their own loot at the defeat position.");
        await ExpectCode("not_found", () => second.PickUpAsync(forest.Id, b.Id, lootA.Id, stop));
        var picked = await first.PickUpAsync(forest.Id, a.Id, lootA.Id, stop);
        var retried = await first.PickUpAsync(forest.Id, a.Id, lootA.Id, stop);
        var pickedB = await second.PickUpAsync(forest.Id, b.Id, lootB.Id, stop);
        Require(picked == retried && picked.Progress is { Level: 1, Experience: 0 } &&
            pickedB.Progress == picked.Progress, "Both players should receive loot once without character experience.");
        foreach (var (backend, id) in new[] { (first, a.Id), (second, b.Id) })
        {
            var bag = await backend.InventoryAsync(id, stop);
            Require(bag.Items is [{ Key: "forest-mark", Quantity: 1 }], "The explorer did not receive exactly one item.");
        }

        await DriveUntil(() => At(playerA, door) && At(playerB, door),
            () => { MoveTo(playerA, door); MoveTo(playerB, door); }, stop);
        var beforeA = Actor(playerA, playerA.ActorId)!.Value;
        var beforeB = Actor(playerB, playerB.ActorId)!.Value;
        Require(beforeA.Health < beforeA.MaxHealth || beforeB.Health < beforeB.MaxHealth,
            "The portal must be exercised with a wounded party.");
        var buff = new byte[4];
        BinaryPrimitives.WriteUInt32LittleEndian(buff, beforeA.MotionRevision);
        Require(playerA.TryQueueAction(2, buff, out _), "Could not queue the pre-portal buff.");
        await DriveUntil(() => AttackBuffOn(playerA, playerA.ActorId) is not null, () => Update(playerA, playerB), stop);
        var chamberA = await first.TraverseAsync(forest.Id, a.Id, door.Key, "portal-a", stop);
        var repeat = await first.TraverseAsync(forest.Id, a.Id, door.Key, "portal-a", stop);
        var chamberB = await second.TraverseAsync(forest.Id, b.Id, door.Key, "portal-b", stop);
        Require(chamberA.Room.Mode == "forest-chamber" && chamberA.Room.Id == chamberB.Room.Id &&
            chamberA.Ticket == repeat.Ticket && chamberA.Room.Node == forest.Node, "Portal visitors did not receive the same child room or retry ticket.");
        playerA.Disconnect();
        playerB.Disconnect();
        using var insideA = Dial(first, chamberA);
        using var insideB = Dial(second, chamberB);
        await DriveUntil(() => Active(insideA, insideB) && insideA.RecordsReady, () => Update(insideA, insideB), stop);
        Require(Actor(insideA, insideA.ActorId)?.Health == beforeA.Health && Actor(insideB, insideB.ActorId)?.Health == beforeB.Health &&
            AttackBuffOn(insideA, insideA.ActorId) is null, "The portal refreshed HP or retained a room-local buff.");
        Require((await second.RoomsAsync(stop)).All(room => room.Id != chamberA.Room.Id), "The child room was in the lobby list.");
        await ExpectCode("forbidden", () => visitor.ReserveAsync(chamberA.Room.Id, c.Id, stop));

        using var waiting = Dial(visitor, await visitor.ReserveAsync(forest.Id, c.Id, stop));
        await DriveUntil(() => Active(waiting), () => Update(insideA, insideB, waiting), stop);
        await DriveUntil(() => At(waiting, door), () => { Update(insideA, insideB); MoveTo(waiting, door); }, stop);
        var waitingActor = waiting.ActorId;
        await ExpectCode("room_full", () => visitor.TraverseAsync(forest.Id, c.Id, door.Key, "portal-full", stop));
        Update(insideA, insideB, waiting);
        // The room directory on the entry node refreshes occupancy asynchronously.
        Require(waiting.ActorId == waitingActor && waiting.State == ClientState.Active &&
            (await first.RoomAsync(forest.Id, stop)).Connected == 1, "A full child room consumed the visitor's source seat.");
        await visitor.LeaveAsync(forest.Id, c.Id, stop);
        waiting.Disconnect();

        var exit = insideA.ReadVisiblePortals().Single();
        await DriveUntil(() => At(insideA, exit) && At(insideB, exit),
            () => { MoveTo(insideA, exit); MoveTo(insideB, exit); }, stop);
        var returnA = await first.TraverseAsync(chamberA.Room.Id, a.Id, exit.Key, "return-a", stop);
        var returnB = await second.TraverseAsync(chamberA.Room.Id, b.Id, exit.Key, "return-b", stop);
        Require(returnA.Room.Id == forest.Id && returnB.Room.Id == forest.Id, "The exit did not return the players to their original forest.");
        insideA.Disconnect();
        insideB.Disconnect();
        using var outsideA = Dial(first, returnA);
        using var outsideB = Dial(second, returnB);
        await DriveUntil(() => Active(outsideA, outsideB), () => Update(outsideA, outsideB), stop);
        Require(Actor(outsideA, outsideA.ActorId)?.Health == beforeA.Health && Actor(outsideB, outsideB.ActorId)?.Health == beforeB.Health,
            "The return portal refreshed the expedition party's HP.");
        var returned = Actor(outsideA, outsideA.ActorId)!.Value.Position;
        await first.LeaveAsync(forest.Id, a.Id, stop);
        await second.LeaveAsync(forest.Id, b.Id, stop);
        outsideA.Disconnect();
        outsideB.Disconnect();
        await first.LogoutAsync(stop);

        using var resumed = new BackendClient(entrance);
        await resumed.LoginAsync(players[0].Username, players[0].Password, stop);
        var character = (await resumed.CharactersAsync(stop)).Single();
        var data = character.Save!.Data;
        var position = data.GetProperty("positions").GetProperty("expedition");
        Require(data.GetProperty("level").GetInt32() == 1 && (!data.TryGetProperty("experience", out var experience) || experience.GetInt64() == 0) &&
            returned == new Position(position.GetProperty("x").GetInt32(), position.GetProperty("z").GetInt32()),
            "The saved profile lost experience, level, or the authoritative return position.");
        Require((await resumed.InventoryAsync(a.Id, stop)).Items is [{ Key: "forest-mark", Quantity: 1 }],
            "The item was missing after a new login.");
        var newForest = await resumed.CreateRoomAsync("恢复后的林地", "expedition", false, stop);
        Require(newForest.Node.Api == entrance, "The test did not move to the other host.");
        using var restored = Dial(resumed, await resumed.ReserveAsync(newForest.Id, a.Id, stop));
        await DriveUntil(() => Active(restored), () => restored.Update(), stop);
        Require(Actor(restored, restored.ActorId)?.Position == returned, "The new room did not load the saved position.");
        await resumed.LeaveAsync(newForest.Id, a.Id, stop);
        await resumed.CloseRoomAsync(newForest.Id, stop);
        await resumed.CloseRoomAsync(chamberA.Room.Id, stop);
        await resumed.CloseRoomAsync(forest.Id, stop);
        Console.WriteLine("Co-op expedition combat, personal loot, idempotent pickup, full portal, return and cross-host progress verified.");
    }

    private static GameClient Dial(BackendClient backend, BackendGrant grant)
    {
        var client = new GameClient(new ClientOptions { AllowDirectIp = grant.Room.Node.DirectIp,
            MapCollision = backend.CreateMapCollision(grant.Map) });
        client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes());
        return client;
    }

    private static async Task<BackendCharacter> LoginExplorer(BackendClient backend, SeamPlayer player, CancellationToken stop)
    {
        await backend.LoginAsync(player.Username, player.Password, stop);
        return (await backend.CharactersAsync(stop)).Single();
    }

    private static ActorState? Actor(GameClient client, uint id)
    {
        foreach (var state in client.LatestActors)
            if (state.Id == id)
                return state;
        return null;
    }

    private static ActorStatus? AttackBuffOn(GameClient client, uint actorId) =>
        Actor(client, actorId) is { } state && state.TryGetStatus(1, out var status) ? status : null;

    private static async Task CheckBuffResume(GameClient caster, GameClient observer, CancellationToken stop)
    {
        var actor = caster.ActorId;
        var command = new byte[4];
        BinaryPrimitives.WriteUInt32LittleEndian(command, Actor(caster, actor)!.Value.MotionRevision);
        Require(caster.TryQueueAction(2, command, out _), "Cannot queue the caster's attack buff.");
        await DriveUntil(() => AttackBuffOn(caster, actor).HasValue && AttackBuffOn(observer, actor).HasValue,
            () => Update(caster, observer), stop);
        var effect = AttackBuffOn(caster, actor)!.Value;
        Require(effect == AttackBuffOn(observer, actor) && effect.ExpiresAtTick > observer.LatestTick &&
            AttackBuffOn(observer, observer.ActorId) is null, "Public buff expiry or actor ownership was lost.");

        ActorStatus? resumed = null;
        void ReadBaseline(AuthorityUpdate update)
        {
            if (update.Stream == AuthorityStream.Snapshot && update.Baseline)
                resumed = AttackBuffOn(observer, actor);
        }
        observer.AuthorityUpdated += ReadBaseline;
        try
        {
            observer.Reconnect();
            await DriveUntil(() => Active(caster, observer), () => Update(caster, observer), stop);
            Require(resumed == effect, "The reconnect baseline omitted or restarted the teammate's active buff.");
        }
        finally
        {
            observer.AuthorityUpdated -= ReadBaseline;
        }
        await DriveUntil(() => caster.LatestTick >= effect.ExpiresAtTick && observer.LatestTick >= effect.ExpiresAtTick,
            () => Update(caster, observer), stop);
        Require(AttackBuffOn(caster, actor) is null && AttackBuffOn(observer, actor) is null,
            "The expired buff survived in a new authoritative snapshot.");
        Console.WriteLine($"The peer observed the buff, recovered its original expiry on reconnect, and observed removal at tick {effect.ExpiresAtTick}.");
    }

    private static void AttackGuard(GameClient client)
    {
        var self = Actor(client, client.ActorId);
        if (self is not { Health: > 0 } player || Actor(client, Guard) is not { Health: > 0 } guard)
        {
            client.Update();
            return;
        }
        var x = guard.Position.X - player.Position.X;
        var z = guard.Position.Z - player.Position.Z;
        var close = (long)x * x + (long)z * z <= 630L * 630L;
        if (close && client.PendingActions == 0 && player.AttackImpactTick == 0 && player.AttackReadyTick <= client.LatestTick)
        {
            Span<byte> command = stackalloc byte[8];
            BinaryPrimitives.WriteUInt32LittleEndian(command, player.MotionRevision);
            BinaryPrimitives.WriteUInt32LittleEndian(command[4..], Guard);
            client.TryQueueAction(1, command, out _);
        }
        client.Update(close ? default : new MoveDirection(Math.Sign(x), Math.Sign(z)));
    }

    private static async Task<BackendLoot> FindDrop(BackendClient backend, string room, string character,
        GameClient a, GameClient b, CancellationToken stop)
    {
        for (var attempt = 0; attempt < 60; attempt++)
        {
            Update(a, b);
            var status = await backend.ExplorationAsync(room, character, stop);
            if (status.Drops is [var drop])
                return drop;
            await Task.Delay(30, stop);
        }
        throw new InvalidOperationException("A combat contributor did not receive their drop.");
    }

    private static void MoveTo(GameClient client, BackendPortal portal) => MoveTo(client, portal.Position, portal.Radius / 2);

    private static void MoveTo(GameClient client, Position point, int radius)
    {
        if (At(client, point, radius) || Actor(client, client.ActorId) is not { } actor)
        {
            client.Update();
            return;
        }
        client.Update(new MoveDirection(Math.Sign(point.X - actor.Position.X), Math.Sign(point.Z - actor.Position.Z)));
    }

    private static bool At(GameClient client, BackendPortal portal) => At(client, portal.Position, portal.Radius / 2);

    private static bool At(GameClient client, Position point, int radius)
    {
        if (Actor(client, client.ActorId) is not { Health: > 0 } actor)
            return false;
        var x = (long)actor.Position.X - point.X;
        var z = (long)actor.Position.Z - point.Z;
        return x * x + z * z <= (long)radius * radius;
    }

    private static bool Active(params GameClient[] clients) => clients.All(client => client.State == ClientState.Active);

    private static void Update(params GameClient[] clients)
    {
        foreach (var client in clients)
        {
            client.Update();
            Require(client.State is not (ClientState.Failed or ClientState.Disconnected),
                $"Exploration UDP disconnected: {client.Error} ({client.TransportReason}).");
        }
    }

    private static async Task DriveUntil(Func<bool> ready, Action drive, CancellationToken stop)
    {
        while (!ready())
        {
            drive();
            await Task.Delay(8, stop);
        }
    }

    private static async Task ExpectCode(string expected, Func<Task> request)
    {
        try { await request(); }
        catch (BackendException error) when (error.Code == expected) { return; }
        throw new InvalidOperationException($"Expected exploration API to return {expected}.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
