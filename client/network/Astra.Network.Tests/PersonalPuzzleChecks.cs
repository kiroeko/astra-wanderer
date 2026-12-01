using System.Text.Json;
using Astra.Network;

internal static class PersonalPuzzleChecks
{
    private const string Switch = "gate-switch";
    private const string Chest = "gate-chest";
    private const int DoorX = 1_300;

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
        await owner.SetPersonalWorldVisitorAsync(world, guest.Session!.Id, canEdit: false, stop);
        var visitor = await guest.VisitPersonalWorldAsync(world, fixture.Guest.Character, stop);
        Require(original.Room.Id == visitor.Room.Id, "Puzzle participants joined different rooms.");
        await owner.PrepareUdpAsync(original.Room.Node, stop);

        using (var first = Dial(owner, original))
        using (var second = Dial(guest, visitor))
        {
            var clients = new[] { first, second };
            await Until(clients, default, () => clients.All(seat => seat.RecordsReady && LocalX(seat) != int.MinValue), "joining the puzzle room", stop);
            await Until(clients, new(1, 0), () => clients.All(seat => LocalX(seat) == DoorX - 1), "stopping at the closed door", stop);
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
            await Until(clients, new(1, 0), () => clients.All(seat => LocalX(seat) >= 1_650), "crossing the opened door", stop);
            foreach (var seat in clients)
                seat.Update(default);

            var firstClaim = await Claim(owner, original, stop);
            var secondClaim = await Claim(guest, visitor, stop);
            Require(firstClaim.Id != secondClaim.Id && firstClaim.Item == new BackendItem("puzzle-token", 1) &&
                firstClaim.Item == secondClaim.Item, "The shared mechanism did not produce independent chest receipts.");
        }

        await owner.CloseRoomAsync(original.Room.Id, stop);
        var reopened = await owner.OpenPersonalWorldAsync("expedition", fixture.Owner.Character, stop);
        Require(reopened.Room.Id != original.Room.Id && reopened.Room.WorldId == world, "The puzzle world did not reopen in a new room.");
        using var restored = Dial(owner, reopened);
        await Until([restored], default, () => restored.RecordsReady && restored.Records.Keys.Any(key => key.Collection == "puzzle.open-doors"),
            "loading the open door in a fresh room baseline", stop);
        var exploration = await owner.ExplorationAsync(reopened.Room.Id, reopened.CharacterId, stop);
        Require(exploration.Nodes.All(node => node.Key != Chest), "The fresh room displayed a consumed personal chest.");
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

    private static int LocalX(GameClient seat)
    {
        foreach (var actor in seat.LatestActors)
            if (actor.Id == seat.ActorId)
                return actor.Position.X;
        return int.MinValue;
    }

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
