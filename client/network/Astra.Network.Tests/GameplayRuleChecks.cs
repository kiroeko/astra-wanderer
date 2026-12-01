using Astra.Network;

internal static class GameplayRuleChecks
{
    public static async Task RunAsync(string origin)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(12));
        var stop = timeout.Token;
        using var api = new BackendClient(origin);
        var username = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await api.RegisterAsync(username, "Pilot", password, stop: stop);
        await api.LoginAsync(username, password, stop);
        if (await api.ModesAsync(stop) is not [{ Key: "arena" }] ||
            await api.TemplatesAsync(stop) is not [{ Key: "pilot", Name: "Pilot" }])
            throw new InvalidOperationException("The configured mode or template catalogue was not served.");
        var character = await api.CreateCharacterAsync("Pilot", "pilot", stop);
        var saved = (await api.CharactersAsync(stop)).Single().Save!.Data;
        if (saved.GetProperty("level").GetInt32() != 3 ||
            saved.GetProperty("attributes").GetProperty("max_health").GetInt32() != 427 ||
            saved.GetProperty("attributes").GetProperty("fishing_luck").GetDouble() != 2.5 ||
            saved.GetProperty("quests")[0].GetString() != "dock")
            throw new InvalidOperationException("PostgreSQL lost authored fields from the configured template.");
        var room = await api.CreateRoomAsync("Custom rules", "arena", false, stop);
        var grant = await api.ReserveAsync(room.Id, character.Id, stop);
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var client = new GameClient(new ClientOptions { AllowDirectIp = grant.Room.Node.DirectIp });
        client.Connect(grant.Room.Node.Udp, room.Id, grant.GetTicketBytes());
        while (client.State != ClientState.Active)
        {
            client.Update();
            if (client.State == ClientState.Failed)
                throw new InvalidOperationException(client.Error);
            await Task.Delay(5, stop);
        }
        if (!client.TryRenderLocal(out var fighter))
            throw new InvalidOperationException("The live fighter was missing from the initial state.");
        if (fighter.State.MaxHealth != 427 + 2 * 7)
            throw new InvalidOperationException($"The live fighter has {fighter.State.MaxHealth} HP after applying the template and growth rules.");
        if (!client.TryQueueAction(1, [], out _))
            throw new InvalidOperationException("The live fighter could not queue a melee attack.");
        BackendInventory inventory;
        do
        {
            client.Update();
            await Task.Delay(25, stop);
            inventory = await api.InventoryAsync(character.Id, stop);
        } while (inventory.CurrencyBalance("gold") == 0);
        if (inventory.CurrencyBalance("gold") != 41 || inventory.Items is not [{ Key: "pilot-medal", Quantity: 3 }])
            throw new InvalidOperationException("The authoritative victory did not commit the configured payout.");
        await api.LeaveAsync(room.Id, character.Id, stop);
        await api.CloseRoomAsync(room.Id, stop);
        Console.WriteLine("Startup rules selected arena, preserved designer fields in PostgreSQL, initialized combat and settled the configured payout.");
    }
}
