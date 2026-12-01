using System.Text.Json;
using Astra.Network;

internal static class FarmChecks
{
    private const string FirstUsername = "farm-first";
    private const string SecondUsername = "farm-second";
    private const string TestPassword = "Local test farm credentials";
    private const string Plot = "1";

    internal static async Task PlantAsync(string survivor, string source, string checkpoint)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(18));
        var stop = timeout.Token;
        using var owner = new BackendClient(source);
        using var visitor = new BackendClient(survivor);
        var a = await Register(owner, FirstUsername, "农场玩家甲", stop);
        var b = await Register(visitor, SecondUsername, "农场玩家乙", stop);
        var room = await owner.CreateRoomAsync("跨节点农场", "farm", false, stop);
        Require(room.Node.Api == source && room.WorldId is not null, "The durable farm did not start on the test host.");
        using var otherEntry = new BackendClient(survivor);
        await otherEntry.LoginAsync(FirstUsername, TestPassword, stop);
        var duplicate = await otherEntry.CreateRoomAsync("打开原农场", "farm", false, stop);
        Require(duplicate.Id == room.Id && duplicate.WorldId == room.WorldId, "Another entry created a second live host for the farm.");

        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var first = Dial(await owner.ReserveAsync(room.Id, a.Id, stop));
        using var second = Dial(await visitor.ReserveAsync(room.Id, b.Id, stop));
        using var firstFarm = new FarmRoomState(first);
        using var secondFarm = new FarmRoomState(second);
        await Until(() => first.State == ClientState.Active && second.State == ClientState.Active, stop, first, second);
        var notices = new List<ActionPrediction>();
        first.PredictionChanged += notices.Add;
        Require(first.TryQueuePredictedAction(77, [], out var prediction), "The client could not start a predicted effect.");
        await Until(() => notices.Count == 2, stop, first, second);
        Require(notices.SequenceEqual(new[] { new ActionPrediction(prediction, 77, PredictionStatus.Pending),
            new ActionPrediction(prediction, 77, PredictionStatus.Rejected) }), "A rejected action did not undo its provisional effect.");
        var planted = await otherEntry.TendFarmAsync(room.Id, a.Id, "1", "plant", "plant-first", stop);
        var retried = await owner.TendFarmAsync(room.Id, a.Id, "1", "plant", "plant-first", stop);
        Require(planted == retried, "The same plant returned another receipt.");
        await Expect("conflict", () => owner.TendFarmAsync(room.Id, a.Id, "1", "harvest", "too-early", stop));
        await Expect("forbidden", () => visitor.TendFarmAsync(room.Id, a.Id, "1", "harvest", "wrong-character", stop));
        await WaitForPlotEventAsync(FarmPlotOperation.Planted, stop, (first, firstFarm), (second, secondFarm));
        var crop = firstFarm.GetPlot(Plot)!;
        Require(crop == secondFarm.GetPlot(Plot), "Both farmers should receive the same plot update.");
        second.Reconnect();
        await Until(() => second.State == ClientState.Active && secondFarm.GetPlot(Plot) != null, stop, first, second);
        Require(secondFarm.GetPlot(Plot) == crop, "A reconnect lost the committed plot.");
        await File.WriteAllTextAsync(checkpoint, JsonSerializer.Serialize(new SavedFarm(room.Id, room.WorldId!, crop, planted)), stop);
    }

    internal static async Task RestoreAsync(string survivor, string checkpoint, long expectedQuantity)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(31));
        var stop = timeout.Token;
        var saved = JsonSerializer.Deserialize<SavedFarm>(await File.ReadAllTextAsync(checkpoint, stop))!;
        using var owner = new BackendClient(survivor);
        using var ownerAgain = new BackendClient(survivor);
        using var visitor = new BackendClient(survivor);
        await owner.LoginAsync(FirstUsername, TestPassword, stop);
        await ownerAgain.LoginAsync(FirstUsername, TestPassword, stop);
        await visitor.LoginAsync(SecondUsername, TestPassword, stop);
        var a = (await owner.CharactersAsync(stop)).Single();
        var b = (await visitor.CharactersAsync(stop)).Single();
        while ((await owner.RoomsAsync(stop)).Any(room => room.Id == saved.Room))
            await Task.Delay(150, stop);
        // Let maintenance remove the expired directory row and its seat claims.
        await Task.Delay(2_200, stop);
        var farm = await owner.CreateRoomAsync("恢复后的农场", "farm", false, stop);
        Require(farm.Id != saved.Room && farm.WorldId == saved.World && farm.Node.Api == survivor,
            "The surviving process did not reopen the original saved world.");

        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var first = Dial(await owner.ReserveAsync(farm.Id, a.Id, stop));
        using var second = Dial(await visitor.ReserveAsync(farm.Id, b.Id, stop));
        using var firstFarm = new FarmRoomState(first);
        using var secondFarm = new FarmRoomState(second);
        await Until(() => firstFarm.GetPlot(Plot) != null && secondFarm.GetPlot(Plot) != null, stop, first, second);
        Require(firstFarm.GetPlot(Plot) == saved.Crop, "The crop or its offline growth timestamp was lost.");
        var retriedPlant = await owner.TendFarmAsync(farm.Id, a.Id, "1", "plant", "plant-first", stop);
        Require(retriedPlant == saved.Plant, "Reopening the farm discarded the plant receipt.");
        await Expect("forbidden", () => visitor.TendFarmAsync(farm.Id, b.Id, "1", "harvest", "visitor-harvest", stop));
        var config = await owner.ConfigAsync("farm-harvest", stop);
        Require(!config.Default && config.Value.GetProperty("turnip_quantity").GetInt64() == expectedQuantity,
            "The surviving host did not expose the published harvest configuration.");
        var harvests = await Task.WhenAll(new[] { owner, ownerAgain }
            .Select(api => api.TendFarmAsync(farm.Id, a.Id, "1", "harvest", "harvest-first", stop)));
        Require(harvests[0] == harvests[1] && harvests[0].Reward is { Key: "farm-turnip" } reward && reward.Quantity == expectedQuantity,
            "Concurrent delivery of the same harvest did not reuse the credited receipt.");
        await Expect("conflict", () => owner.TendFarmAsync(farm.Id, a.Id, "2", "harvest", "harvest-first", stop));
        await WaitForPlotEventAsync(FarmPlotOperation.Harvested, stop, (first, firstFarm), (second, secondFarm));
        Require((await owner.InventoryAsync(a.Id, stop)).Items is [{ Key: "farm-turnip" } item] && item.Quantity == expectedQuantity,
            "Harvest awarded a balance different from the configured reward.");
        Console.WriteLine("Durable farm, record-ordered effects, host failure, offline growth and idempotent configured harvest verified.");
    }

    private static async Task<BackendCharacter> Register(BackendClient backend, string username, string name, CancellationToken stop)
    {
        await backend.RegisterAsync(username, name, TestPassword, stop: stop);
        await backend.LoginAsync(username, TestPassword, stop);
        return await backend.CreateCharacterAsync(name, "vanguard", stop);
    }

    private static GameClient Dial(BackendGrant grant)
    {
        var client = new GameClient(new ClientOptions { AllowDirectIp = true });
        client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes());
        return client;
    }

    private static async Task Until(Func<bool> condition, CancellationToken stop, params GameClient[] players)
    {
        while (!condition())
        {
            foreach (var player in players)
            {
                player.Update();
                Require(player.State != ClientState.Failed, player.Error ?? "A farm connection failed.");
            }
            await Task.Delay(7, stop);
        }
    }

    private static Task WaitForPlotEventAsync(FarmPlotOperation expected, CancellationToken stop,
        params (GameClient Client, FarmRoomState State)[] players)
    {
        var seen = new HashSet<GameClient>();
        return Until(() =>
        {
            foreach (var (player, farm) in players)
            foreach (var notice in player.Events)
            {
                Require(FarmPlotChange.Read(notice) is [{ Plot: 1 } change] && change.Operation == expected &&
                    notice.Index == 0 && seen.Add(player),
                    "A farm client received an unexpected or duplicate plot effect.");
                Require(player.RecordsReady && player.RecordsTick >= notice.Tick &&
                    (farm.GetPlot(Plot) != null) == (expected == FarmPlotOperation.Planted),
                    "The farm effect escaped before the plot state was committed.");
            }
            return seen.Count == players.Length;
        }, stop, players.Select(player => player.Client).ToArray());
    }

    private static async Task Expect(string code, Func<Task> attempt)
    {
        try { await attempt(); }
        catch (BackendException error) when (error.Code == code) { return; }
        throw new InvalidOperationException($"Expected {code} for the farm operation.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }

    private sealed record SavedFarm(string Room, string World, FarmCrop Crop, FarmReceipt Plant);
}
