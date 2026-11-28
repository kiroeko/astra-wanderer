using Astra.Network;

internal static class LiveChecks
{
    internal static async Task RunAsync(string entry, string host)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(24));
        var stop = timeout.Token;
        using var owner = new BackendClient(host);
        using var observer = new BackendClient(entry);
        using var outsider = new BackendClient(entry);
        var observerEmail = $"live-{Guid.NewGuid():N}@example.test";
        var observerPassword = Guid.NewGuid().ToString("N");
        var a = await Register(owner, "目录房主", stop);
        var b = await Register(observer, "目录访客", stop, observerEmail, observerPassword);
        var c = await Register(outsider, "目录旁观", stop);
        await using var directory = observer.LiveAsync(stop: stop).GetAsyncEnumerator(stop);
        await WaitFor(directory, BackendChange.Ready);
        var practice = new Dictionary<string, string> { ["purpose"] = "practice" };
        var other = new Dictionary<string, string> { ["purpose"] = "other" };
        var room = await owner.CreateRoomWithLabelsAsync("A practice", "arena", false, practice, stop);
        await owner.CreateRoomWithLabelsAsync("B practice", "arena", false, practice, stop);
        await owner.CreateRoomWithLabelsAsync("C hidden", "arena", true, practice, stop);
        await owner.CreateRoomWithLabelsAsync("D other", "arena", false, other, stop);
        await WaitFor(directory, BackendChange.Rooms);

        var query = new BackendRoomQuery(Mode: "arena", Sort: "name", Limit: 1, MinSeats: 2, Labels: practice);
        var first = await observer.SearchRoomsAsync(query, stop);
        var second = await observer.SearchRoomsAsync(query with { Offset = 1 }, stop);
        var last = await observer.SearchRoomsAsync(query with { Offset = 2 }, stop);
        Require(first is [{ Name: "A practice" }] && second is [{ Name: "B practice" }] && last.Length == 0,
            "The paged labelled directory leaked a private room or sorted incorrectly.");
        await Expect("invalid", () => owner.CreateRoomWithLabelsAsync("Invalid", "arena", false,
            new Dictionary<string, string> { ["unregistered"] = "value" }, stop));

        await owner.RequestFriendAsync(observer.Session!.Id, stop);
        await WaitFor(directory, BackendChange.Notifications);
        Require((await observer.NotificationsAsync(unread: true, stop: stop)).Any(notification => notification.Kind == "friend_request"),
            "The notification invalidation arrived before its durable data.");

        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var firstPlayer = Dial(await owner.ReserveAsync(room.Id, a.Id, stop));
        using var secondPlayer = Dial(await observer.ReserveAsync(room.Id, b.Id, stop));
        while (firstPlayer.State != ClientState.Active || secondPlayer.State != ClientState.Active)
        {
            firstPlayer.Update();
            secondPlayer.Update();
            await Task.Delay(8, stop);
        }
        using var chatOrigin = new BackendClient(room.Node.Api == entry ? host : entry);
        await chatOrigin.LoginAsync(observerEmail, observerPassword, stop);
        await using var chat = chatOrigin.LiveAsync(new("room", room.Id, b.Id), stop).GetAsyncEnumerator(stop);
        await WaitFor(chat, BackendChange.Ready);
        await Expect("forbidden", async () =>
        {
            await using var forbidden = outsider.LiveAsync(new("room", room.Id, c.Id), stop).GetAsyncEnumerator(stop);
            await forbidden.MoveNextAsync();
        });
        await owner.SendChatAsync("room", room.Id, "live message", "live-room-chat", a.Id, stop);
        await WaitFor(chat, BackendChange.Chat);
        Require((await observer.ChatHistoryAsync("room", room.Id, b.Id, stop: stop)).Any(message => message.Body == "live message"),
            "The authorized live chat subscriber did not see the durable message.");
        await observer.LeaveAsync(room.Id, b.Id, stop);
        await owner.SendChatAsync("room", room.Id, "after seat is removed", "live-after-leave", a.Id, stop);
        while (await chat.MoveNextAsync())
            Require(chat.Current != BackendChange.Chat, "A removed seat kept receiving live chat signals.");

        await owner.LeaveAsync(room.Id, a.Id, stop);
        var labels = new BackendMatchOptions { Labels = practice };
        Require((await observer.MatchAsync("arena", "", b.Id, stop: stop, options: labels)).State == "queued", "Expected a waiting match.");
        await WaitFor(directory, BackendChange.Matchmaking);
        Require((await outsider.MatchAsync("arena", "", c.Id, stop: stop, options: labels with { Labels = other })).State == "queued",
            "Incompatible labels matched.");
        await outsider.CancelMatchAsync(stop);
        Require((await outsider.MatchAsync("arena", "", c.Id, stop: stop, options: labels)).Grant?.Room.Labels?["purpose"] == "practice",
            "The matched room did not retain its compatible labels.");
        await WaitFor(directory, BackendChange.Matchmaking);
        Require((await observer.CurrentMatchAsync(stop)).State == "matched", "The matched ticket was unavailable after its live signal.");
        Console.WriteLine("Labelled pagination, cross-host room and chat updates, membership revalidation, and label matching verified.");
    }

    private static async Task<BackendCharacter> Register(BackendClient api, string name, CancellationToken stop,
        string? email = null, string? password = null)
    {
        email ??= $"live-{Guid.NewGuid():N}@example.test";
        password ??= Guid.NewGuid().ToString("N");
        await api.RegisterAsync(email, name, password, stop);
        await api.LoginAsync(email, password, stop);
        return await api.CreateCharacterAsync(name, "vanguard", stop);
    }

    private static GameClient Dial(BackendGrant grant)
    {
        var client = new GameClient(new ClientOptions { AllowDirectIp = true });
        client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes());
        return client;
    }

    private static async Task WaitFor(IAsyncEnumerator<BackendChange> stream, BackendChange change)
    {
        while (await stream.MoveNextAsync())
            if (stream.Current == change)
                return;
        throw new InvalidOperationException($"The live stream ended before {change}.");
    }

    private static async Task Expect(string code, Func<Task> call)
    {
        try { await call(); }
        catch (BackendException error) when (error.Code == code) { return; }
        throw new InvalidOperationException($"Expected {code}.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
