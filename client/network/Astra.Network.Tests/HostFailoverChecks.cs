using System.Text.Json;
using Astra.Network;
using Astra.Network.Wire;

internal static class HostFailoverChecks
{
    private static readonly JsonSerializerOptions Json = new(JsonSerializerDefaults.Web)
    {
        PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower,
    };

    internal static async Task RunAsync(bool checkListing)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(checkListing ? 45 : 35));
        var stop = timeout.Token;
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var original = await ReadGrantsAsync(stop);
        using var oldFirst = Dial(original[0]);
        using var oldSecond = Dial(original[1]);
        await UntilAsync(() => ShareRoom(oldFirst, oldSecond), stop, oldFirst, oldSecond);
        var epoch = oldFirst.Epoch;
        Console.WriteLine("HOST_FAILOVER_ACTIVE");

        if (checkListing)
            await ObserveListingRecoveryAsync(oldFirst, oldSecond, stop);

        // Keep driving the established sessions while the harness kills the owning host
        // and waits for the database lease to expire.
        var replacements = Task.Run(() => ReadGrantsAsync(stop), stop);
        await UntilAsync(() => IsStopped(oldFirst) && IsStopped(oldSecond), stop, oldFirst, oldSecond);
        Console.WriteLine($"HOST_FAILOVER_FENCED {oldFirst.ServerFailure} {oldSecond.ServerFailure}");
        var next = await replacements;
        Require(next[0].Room.Id != original[0].Room.Id && next[0].CharacterId == original[0].CharacterId &&
            next[1].CharacterId == original[1].CharacterId, "Replacement grants did not target the original characters in a new room.");

        var stale = next[0] with { Ticket = original[0].Ticket };
        using (var invalid = Dial(stale))
        {
            await UntilAsync(() => IsStopped(invalid) || invalid.State == ClientState.Active, stop, invalid);
            Require(invalid.ServerFailure == FailureCode.Unauthorized, "The surviving host accepted a stale UDP grant.");
        }

        using var first = Dial(next[0]);
        using var second = Dial(next[1]);
        await ObserveSharedRoomAsync(first, second, stop);
        Require(first.Epoch != epoch, "Replacement room did not publish a new authority epoch.");
        Console.WriteLine("Both GNS clients resumed play in the replacement room; the old grant was rejected.");
    }

    private static async Task ObserveListingRecoveryAsync(GameClient first, GameClient second, CancellationToken stop)
    {
        var epoch = first.Epoch;
        var firstActor = first.ActorId;
        var secondActor = second.ActorId;
        // The harness removes only the discovery projection. Wait for its
        // signal without pausing either established GNS connection.
        var listingProbe = Task.Run(Console.ReadLine, stop);
        await UntilAsync(() => listingProbe.IsCompleted, stop, first, second);
        Require(await listingProbe == "listing-check", "Missing fixture listing recovery check.");
        var firstTick = first.LatestTick;
        var secondTick = second.LatestTick;
        await UntilAsync(() => (first.LatestTick > firstTick && second.LatestTick > secondTick) ||
            IsStopped(first) || IsStopped(second), stop, first, second);
        Require(ShareRoom(first, second) && first.Epoch == epoch &&
            first.ActorId == firstActor && second.ActorId == secondActor,
            "Listing recovery interrupted the original authority seats.");
        Console.WriteLine("HOST_FAILOVER_LISTING_ACTIVE");
    }

    internal static async Task CheckGrantsAsync()
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(10));
        var stop = timeout.Token;
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var grants = await ReadGrantsAsync(stop);
        using var first = Dial(grants[0]);
        using var second = Dial(grants[1]);
        await ObserveSharedRoomAsync(first, second, stop);
        Console.WriteLine("Both matching grants reached the same GNS room and advanced its snapshots.");
    }

    private static async Task ObserveSharedRoomAsync(GameClient first, GameClient second, CancellationToken stop)
    {
        await UntilAsync(() => ShareRoom(first, second), stop, first, second);
        var firstBaseline = first.LatestTick;
        var secondBaseline = second.LatestTick;
        await UntilAsync(() => first.LatestTick > firstBaseline && second.LatestTick > secondBaseline, stop, first, second);
    }

    private static async Task<BackendGrant[]> ReadGrantsAsync(CancellationToken stop)
    {
        var line = await Console.In.ReadLineAsync(stop) ?? throw new InvalidDataException("Missing fixture room grants.");
        var grants = JsonSerializer.Deserialize<BackendGrant[]>(line, Json);
        if (grants is not [var first, var second] || first.Room.Id != second.Room.Id || first.CharacterId == second.CharacterId)
            throw new InvalidDataException("The fixture must supply two different characters in the same room.");
        return grants;
    }

    private static GameClient Dial(BackendGrant grant)
    {
        var client = new GameClient(new ClientOptions { AllowDirectIp = true, JoinTimeout = TimeSpan.FromSeconds(4) });
        try { client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes()); }
        catch { client.Dispose(); throw; }
        return client;
    }

    private static bool IsStopped(GameClient client) => client.State is ClientState.Disconnected or ClientState.Failed;

    private static bool ShareRoom(GameClient first, GameClient second) =>
        first.State == ClientState.Active && second.State == ClientState.Active && first.Epoch != 0 && first.Epoch == second.Epoch &&
        first.ActorId != second.ActorId && Sees(first, second.ActorId) && Sees(second, first.ActorId);

    private static bool Sees(GameClient client, uint actor)
    {
        foreach (var visible in client.LatestActors)
            if (visible.Id == actor) return true;
        return false;
    }

    private static async Task UntilAsync(Func<bool> condition, CancellationToken stop, params GameClient[] clients)
    {
        while (!condition())
        {
            stop.ThrowIfCancellationRequested();
            foreach (var client in clients)
                client.Update();
            await Task.Delay(5, stop);
        }
    }

    private static void Require(bool condition, string message)
    {
        if (!condition) throw new InvalidOperationException(message);
    }
}
