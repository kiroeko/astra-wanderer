using System.Text.Json;
using Astra.Network;
using Astra.Network.Wire;

internal static class RoomFixtureChecks
{
    private static readonly TimeSpan WaitTimeout = TimeSpan.FromSeconds(6);

    internal static async Task RunAsync(string origin)
    {
        using var budget = new CancellationTokenSource(TimeSpan.FromSeconds(30));
        var stop = budget.Token;
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var api = new BackendClient(origin);
        var email = $"room-fixture-{Guid.NewGuid():N}@example.test";
        var password = Guid.NewGuid().ToString("N");
        await api.RegisterAsync(email, "Fixture", password, stop);
        await api.LoginAsync(email, password, stop);
        var character = await api.CreateCharacterAsync("Fixture", "vanguard", stop);

        foreach (var mode in new[] { "arena", "farm" })
        {
            var room = await api.CreateRoomAsync($"SDK {mode}", mode, true, stop);
            try
            {
                var grant = await api.ReserveAsync(room.Id, character.Id, stop);
                using var client = await RoomTestClient.ConnectAsync(api, grant, WaitTimeout, stop);
                await client.NextSnapshotAsync(stop);
                if (mode == "arena") await CheckArenaAsync(client, stop);
                else await CheckFarmAsync(client, api, room.Id, character.Id, stop);
            }
            finally
            {
                // Closing our own test room releases both reserved and joined seats, even after cancellation.
                using var cleanup = new CancellationTokenSource(TimeSpan.FromSeconds(4));
                await api.CloseRoomAsync(room.Id, cleanup.Token);
            }
        }
        Console.WriteLine("SDK room fixture passed: committed baselines, advancing snapshots, correlated receipts, arena buff and farm plot patch.");
    }

    private static async Task CheckArenaAsync(RoomTestClient client, CancellationToken stop)
    {
        const uint attackBuff = 2, attackBuffStatus = 1;
        using var attributes = CombatAttributes.Bind(client.Connection);
        var root = attributes.Roots.Values.SingleOrDefault();
        if (root?.Stats.TryGetValue("attack_damage", out var damage) != true)
            throw new InvalidDataException("The owner's native attribute baseline is missing.");
        var baseDamage = damage.AsInteger();
        var changes = new List<StateGraphChange>();
        using var watch = root.WatchStats((_, change) => changes.Add(change));
        var damageRecord = client.ObserveRecord(new RoomRecordKey(CombatAttributes.Collection, $"{root.Id}.{root.Id}.stats.attack_damage"));
        var buff = client.QueueAction(attackBuff, []);
        var unknown = client.QueueAction(77, []);
        var malformed = client.QueueAction(attackBuff, [0]);
        // Wait out of order, including an unrelated snapshot between replies.
        var rejected = await client.WaitForReceiptAsync(unknown, stop);
        var invalidSize = await client.WaitForReceiptAsync(malformed, stop);
        await client.NextSnapshotAsync(stop);
        var applied = await client.WaitForReceiptAsync(buff, stop);
        if (applied.Sequence != buff || applied.Code != ResultCode.Applied ||
            rejected.Sequence != unknown || rejected.Code != ResultCode.Rejected ||
            invalidSize.Sequence != malformed || invalidSize.Code != ResultCode.Rejected)
            throw new InvalidDataException($"Wrong arena receipts: {applied}, {rejected}, {invalidSize}.");
        await client.WaitForLocalActorAsync("arena attack buff",
            actor => actor.TryGetStatus(attackBuffStatus, out var status) && status.ExpiresAtTick > applied.Tick,
            applied.Tick, stop);
        await client.WaitForRecordChangeAsync(damageRecord,
            bytes => bytes.HasValue && StateGraphValue.Read(bytes.Value.Span).AsInteger() == baseDamage + 5, stop);
        if (root.Stats["attack_damage"].AsInteger() != baseDamage + 5 ||
            changes is not [{ EntryKey: "attack_damage", Kind: StateGraphChangeKind.Updated }])
            throw new InvalidDataException("The typed graph missed an effective C++ Buff attribute.");
    }

    private static async Task CheckFarmAsync(RoomTestClient client, BackendClient api, string room, string character,
        CancellationToken stop)
    {
        var plot = client.ObserveRecord(new RoomRecordKey("farm.graph", "farm.crop-1.planter"));
        var untouched = client.ObserveRecord(new RoomRecordKey("farm.graph", "farm.crop-2.planter"));
        if (plot.Value.HasValue || untouched.Value.HasValue) throw new InvalidDataException("The new farm already had crops.");
        var sequence = client.QueueAction(77, []);
        var rejected = await client.WaitForReceiptAsync(sequence, stop);
        if (rejected.Code != ResultCode.Rejected || rejected.Sequence != sequence)
            throw new InvalidDataException($"Wrong farm receipt for {sequence}: {rejected}.");
        var planted = await api.TendFarmAsync(room, character, "1", "plant", Guid.NewGuid().ToString("N"), stop);
        if (planted.Plot != "1" || planted.Revision == 0) throw new InvalidDataException("Plant did not commit a farm revision.");
        var change = await client.WaitForRecordChangeAsync(plot,
            bytes => bytes.HasValue && JsonSerializer.Deserialize<string>(bytes.Value.Span) == character, stop);
        if (change.Tick <= plot.Tick) throw new InvalidDataException("The crop arrived outside a newer committed record patch.");

        // A changed room revision cannot satisfy a waiter for a different unchanged key.
        try
        {
            await client.WaitForRecordChangeAsync(untouched, _ => true, stop, TimeSpan.FromMilliseconds(100));
            throw new InvalidDataException("Another plot's patch incorrectly satisfied the wait.");
        }
        catch (TimeoutException error) when (error.Message.Contains(room, StringComparison.Ordinal) &&
            error.Message.Contains("farm.graph/farm.crop-2.planter", StringComparison.Ordinal) && error.Message.Contains("records=", StringComparison.Ordinal)) { }

        using var cancelled = new CancellationTokenSource();
        cancelled.Cancel();
        try
        {
            await client.NextSnapshotAsync(cancelled.Token);
            throw new InvalidDataException("An already-cancelled fixture wait succeeded.");
        }
        catch (OperationCanceledException error) when (error.CancellationToken == cancelled.Token) { }
        await client.NextSnapshotAsync(stop);
    }
}
