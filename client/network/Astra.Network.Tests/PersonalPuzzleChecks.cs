using System.Buffers.Binary;
using System.Net;
using System.Text.Json;
using Astra.Network;

internal static class PersonalPuzzleChecks
{
    private const string Switch = "gate-switch";
    private const string Chest = "gate-chest";
    private const string Mint = "mint";
    private const int DoorX = 1_300;
    private const uint Guard = 1u << 31;

    private sealed record Account(string Username, string Password, string Character);
    private sealed record Fixture(string Origin, Account Owner, Account Guest);

    internal static async Task RunAsync()
    {
        var fixture = JsonSerializer.Deserialize<Fixture>(Console.ReadLine()!, new JsonSerializerOptions(JsonSerializerDefaults.Web))!;
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(25));
        var stop = timeout.Token;
        using var owner = new BackendClient(fixture.Origin);
        using var guest = new BackendClient(fixture.Origin);
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        await owner.LoginAsync(fixture.Owner.Username, fixture.Owner.Password, stop);
        await guest.LoginAsync(fixture.Guest.Username, fixture.Guest.Password, stop);

        var original = await owner.OpenPersonalWorldAsync("expedition", fixture.Owner.Character, stop);
        var world = original.Room.WorldId!;
        var departed = (await guest.ContinuePlayerAsync(stop)).Grant;
        await owner.PrepareUdpAsync(original.Room.Node, stop);

        using (var first = Dial(owner, original))
        {
            await owner.RequestFriendAsync(guest.Session!.Id, stop);
            await guest.AcceptFriendAsync(owner.Session!.Id, stop);
            await owner.SetWorldVisitPolicyAsync(world, "friends_open", stop);
            BackendGrant visitor;
            using (var starting = Dial(guest, departed))
            {
                await Until([first, starting], default, () => first.RecordsReady && starting.RecordsReady,
                    "joining both players' home worlds", stop);
                while (true)
                {
                    try
                    {
                        visitor = await guest.EnterFriendWorldAsync(owner.Session.Id, stop);
                        break;
                    }
                    catch (BackendException error) when (error.Code is "world_visit_source_required" or "world_owner_offline")
                    {
                        first.Update();
                        starting.Update();
                        await Task.Delay(40, stop);
                    }
                }
            }
            Require(original.Room.Id == visitor.Room.Id, "Puzzle participants joined different rooms.");
            using var second = Dial(guest, visitor);
            var clients = new[] { first, second };
            await Until(clients, default, () => clients.All(seat => seat.RecordsReady && LocalX(seat) != int.MinValue), "joining the puzzle room", stop);
            await Until(clients, new(1, 0), () => clients.All(seat => LocalX(seat) == DoorX - 1), "stopping at the closed door", stop);
            var stoppedAt = clients.Select(seat => (Tick: seat.LatestTick, Move: seat.LastMoveAcknowledged)).ToArray();
            await Until(clients, default, () => clients.Select((seat, i) => LocalX(seat) == DoorX - 1 &&
                seat.LatestTick >= stoppedAt[i].Tick + 12 && seat.LastMoveAcknowledged > stoppedAt[i].Move).All(stopped => stopped),
                "settling both neutral moves before opening the door", stop);
            Require(clients.All(seat => seat.MapCollision!.TryReadSegment(new(DoorX - 1, 0), new(DoorX + 40, 0), out var geometry) &&
                geometry.Any(block => block.Mechanism == Switch)), "The closed door is absent from prediction geometry.");
            var closed = await ReadChest(owner, original, stop);
            Require(closed is { Locked: true, Ready: false }, "The owner's unopened mechanism did not lock the chest.");
            await ExpectCode(() => owner.ClaimCollectionAsync(original.Room.Id, original.CharacterId, Chest, closed.Generation, stop), "collection_locked");
            await ExpectCode(() => owner.ClaimCollectionAsync(original.Room.Id, original.CharacterId, "wall-chest", 1, stop), "interaction_out_of_range");
            await ExpectCode(() => guest.ActivateWorldObjectAsync(visitor.Room.Id, visitor.CharacterId, Switch, "unauthorized", stop), "forbidden");
            await owner.ActivateWorldObjectAsync(original.Room.Id, original.CharacterId, Switch, "open-door", stop);
            await Until(clients, default, () => clients.All(seat => seat.Records.Keys.Any(key => key.Collection == "puzzle.open-doors") &&
                seat.MapCollision!.TryReadSegment(new(DoorX - 1, 0), new(DoorX + 40, 0), out var geometry) &&
                geometry.All(block => block.Mechanism != Switch)), "applying the door record to both followers' collision", stop);
            await owner.ResetPuzzleAsync(original.Room.Id, original.CharacterId, "gate", "reset-door", stop);
            await Until(clients, default, () => clients.All(seat => seat.MapCollision!.TryReadSegment(
                new(DoorX - 1, 0), new(DoorX + 40, 0), out var geometry) && geometry.Any(block => block.Mechanism == Switch)),
                "restoring the doorway collision on both clients", stop);
            await owner.ActivateWorldObjectAsync(original.Room.Id, original.CharacterId, Switch, "reopen-door", stop);
            await Until(clients, new(1, 0), () => clients.All(seat => LocalX(seat) >= 1_650), "crossing the opened door", stop);
            foreach (var seat in clients)
                seat.Update(default);

            var guestView = await guest.ExplorationAsync(visitor.Room.Id, visitor.CharacterId, stop);
            Require(guestView.Nodes.All(node => node.Key != Chest), "A visitor saw the owner's chest as a collection node.");
            await ExpectCode(() => guest.ClaimCollectionAsync(visitor.Room.Id, visitor.CharacterId, Chest, 1, stop), "forbidden");
            var claim = await Claim(owner, original, stop);
            var retry = await owner.ClaimCollectionAsync(original.Room.Id, original.CharacterId, Chest, claim.Generation, stop);
            Require(claim.Id == retry.Id && claim.Item == new BackendItem("puzzle-token", 1), "The owner did not get a single durable chest award.");
            var mint = await guest.ClaimCollectionAsync(visitor.Room.Id, visitor.CharacterId, Mint, 1, stop);
            await ExpectCode(() => owner.ClaimCollectionAsync(original.Room.Id, original.CharacterId, Mint, 1, stop), "collection_unavailable");
            Require(mint.Item == new BackendItem("mint", 1), "The gathering award did not go to the collector.");

            await Until(clients, default, () => Actor(first, Guard) is { Health: > 0 }, "streaming the ordinary guard", stop);
            var pilot = Actor(first, first.ActorId)!.Value;
            var attack = new byte[8];
            BinaryPrimitives.WriteUInt32LittleEndian(attack, pilot.MotionRevision);
            BinaryPrimitives.WriteUInt32LittleEndian(attack.AsSpan(4), Guard);
            Require(first.TryQueueAction(1, attack, out _), "The ordinary guard could not be targeted.");
            await Until(clients, default, () => clients.All(seat => Actor(seat, Guard) is { Health: 0 }), "defeating the ordinary guard", stop);
            await guest.LeavePersonalWorldAsync(world, fixture.Guest.Character, stop);
            await owner.LeavePersonalWorldAsync(world, fixture.Owner.Character, stop);
        }

        while (true)
        {
            try { await owner.RoomAsync(original.Room.Id, stop); }
            catch (BackendException error) when (error.Status == HttpStatusCode.NotFound) { break; }
            await Task.Delay(40, stop);
        }
        var reopened = await owner.OpenPersonalWorldAsync("expedition", fixture.Owner.Character, stop);
        Require(reopened.Room.Id != original.Room.Id && reopened.Room.WorldId == world, "The puzzle world did not reopen in a new room.");
        using var restored = Dial(owner, reopened);
        await Until([restored], default, () => restored.RecordsReady && restored.Records.Keys.Any(key => key.Collection == "puzzle.open-doors"),
            "loading the open door in a fresh room baseline", stop);
        Require(Actor(restored, Guard) is null, "Recreating the world skipped an ordinary guard's unfinished cooldown.");
        var exploration = await owner.ExplorationAsync(reopened.Room.Id, reopened.CharacterId, stop);
        Require(exploration.Nodes.All(node => node.Key != Chest), "The fresh room displayed the consumed chest.");
        var mintState = exploration.Nodes.Single(node => node.Key == Mint);
        Require(!mintState.Ready && mintState.Generation == 2, "The fresh room reset the world gathering cooldown.");
        await Until([restored], default, () => Actor(restored, Guard) is { Health: > 0 }, "waiting for the durable guard cooldown", stop);
        var revived = Actor(restored, Guard)!.Value;
        Require(revived.Health == revived.MaxHealth && revived.Position is { X: 2150, Z: 0 },
            "The ordinary guard did not respawn from its authored state.");
        Console.WriteLine("PERSONAL_PUZZLE_PASS");
    }

    private static GameClient Dial(BackendClient api, BackendGrant grant)
    {
        var node = grant.Room.Node;
        var client = new GameClient(new ClientOptions { MapCollision = api.CreateMapCollision(grant.Map), ExpectedUdpHost = node.UdpIdentity });
        client.Connect(node.Udp, grant.Room.Id, grant.GetTicketBytes(), authorityGeneration: grant.AuthorityGeneration ?? "");
        return client;
    }

    private static async Task<BackendCollectionNode> ReadChest(BackendClient api, BackendGrant grant, CancellationToken stop) =>
        (await api.ExplorationAsync(grant.Room.Id, grant.CharacterId, stop)).Nodes.Single(node => node.Key == Chest);

    private static async Task<BackendCollectionReceipt> Claim(BackendClient api, BackendGrant grant, CancellationToken stop)
    {
        var chest = await ReadChest(api, grant, stop);
        Require(chest is { Locked: false, Ready: true }, "The mechanism did not unlock the personal chest.");
        return await api.ClaimCollectionAsync(grant.Room.Id, grant.CharacterId, Chest, chest.Generation, stop);
    }

    private static ActorState? Actor(GameClient seat, uint id)
    {
        foreach (var actor in seat.LatestActors)
            if (actor.Id == id)
                return actor;
        return null;
    }

    private static int LocalX(GameClient seat) => Actor(seat, seat.ActorId)?.Position.X ?? int.MinValue;

    private static async Task Until(GameClient[] seats, MoveDirection direction, Func<bool> done, string phase, CancellationToken stop)
    {
        using var window = CancellationTokenSource.CreateLinkedTokenSource(stop);
        window.CancelAfter(TimeSpan.FromSeconds(7));
        try
        {
            while (!done())
            {
                foreach (var seat in seats)
                {
                    seat.Update(direction);
                    Require(seat.State is not (ClientState.Failed or ClientState.Disconnected), $"{phase}: {seat.ServerFailure} {seat.Error}");
                }
                await Task.Delay(8, window.Token);
            }
        }
        catch (OperationCanceledException) when (window.IsCancellationRequested)
        {
            throw new TimeoutException($"{phase}: {string.Join(", ", seats.Select(seat => $"{seat.State} at {LocalX(seat)}"))}");
        }
    }

    private static async Task ExpectCode(Func<Task> action, string code)
    {
        try { await action(); }
        catch (BackendException error) when (error.Code == code) { return; }
        throw new InvalidOperationException($"Expected {code}.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
