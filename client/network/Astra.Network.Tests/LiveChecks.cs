using Astra.Network;
using System.Text.Json;

internal static class LiveChecks
{
    internal static async Task RunAsync(string entry, string host)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(24));
        var stop = timeout.Token;
        using var owner = new BackendClient(host);
        using var observer = new BackendClient(entry);
        using var outsider = new BackendClient(entry);
        var observerUsername = Guid.NewGuid().ToString("N");
        var observerPassword = Guid.NewGuid().ToString("N");
        var a = await Register(owner, "目录房主", stop);
        var b = await Register(observer, "目录访客", stop, observerUsername, observerPassword);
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
        var firstCursorPage = await observer.SearchRoomPageAsync(query, stop: stop);
        Require(firstCursorPage.Rooms is [{ Name: "A practice" }] && firstCursorPage.Next is { Length: > 0 },
            "The room cursor page did not produce the same first visible room and a continuation.");
        var secondCursorPage = await observer.SearchRoomPageAsync(query, firstCursorPage.Next!, stop);
        Require(secondCursorPage.Rooms is [{ Name: "B practice" }] && secondCursorPage.Next is null,
            "The room cursor did not advance to the last visible room.");
        await Expect("invalid", () => outsider.SearchRoomPageAsync(query, firstCursorPage.Next!, stop));
        await Expect("invalid", () => owner.CreateRoomWithLabelsAsync("Invalid", "arena", false,
            new Dictionary<string, string> { ["unregistered"] = "value" }, stop));

        var visibleQuery = query with { Limit = 2 };
        BackendGrant firstReservation;
        using (var roomFeedStop = CancellationTokenSource.CreateLinkedTokenSource(stop))
        await using (var roomFeed = observer.WatchPublicRoomsAsync(visibleQuery, roomFeedStop.Token).GetAsyncEnumerator())
        {
            Require(await roomFeed.MoveNextAsync() && roomFeed.Current.Rooms is [{ Name: "A practice" }, { Name: "B practice" }],
                "The shared public lobby did not send a clean filtered snapshot.");
            await using var accountFeed = outsider.LiveAsync(stop: stop, roomChanges: false).GetAsyncEnumerator(stop);
            await WaitFor(accountFeed, BackendChange.Ready);
            var baseline = roomFeed.Current.Revision;
            firstReservation = await owner.ReserveAsync(room.Id, a.Id, stop);
            Require(await roomFeed.MoveNextAsync() && roomFeed.Current.Revision > baseline &&
                roomFeed.Current.Rooms is [{ Name: "B practice" }], "The shared lobby did not remove a room that fell below its free-seat filter.");
            await owner.RequestFriendAsync(outsider.Session!.Id, stop);
            Require(await accountFeed.MoveNextAsync() && accountFeed.Current == BackendChange.Notifications,
                "The account-only stream lost notifications or still emitted room changes.");
            await StopRoomFeedAsync(roomFeed, roomFeedStop);
        }
        using (var roomFeedStop = CancellationTokenSource.CreateLinkedTokenSource(stop))
        await using (var reconnected = observer.WatchPublicRoomsAsync(visibleQuery, roomFeedStop.Token).GetAsyncEnumerator())
        {
            Require(await reconnected.MoveNextAsync() && reconnected.Current.Rooms is [{ Name: "B practice" }],
                "Reconnecting the public directory did not start from a fresh baseline.");
            await StopRoomFeedAsync(reconnected, roomFeedStop);
        }
        await owner.RequestFriendAsync(observer.Session!.Id, stop);
        await WaitFor(directory, BackendChange.Notifications);
        Require((await observer.NotificationsAsync(unread: true, stop: stop)).Any(notification => notification.Kind == "friend_request"),
            "The notification invalidation arrived before its durable data.");

        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var firstPlayer = Dial(firstReservation);
        using var secondPlayer = Dial(await observer.ReserveAsync(room.Id, b.Id, stop));
        while (firstPlayer.State != ClientState.Active || secondPlayer.State != ClientState.Active)
        {
            firstPlayer.Update();
            secondPlayer.Update();
            await Task.Delay(8, stop);
        }
        using var chatOrigin = new BackendClient(room.Node.Api == entry ? host : entry);
        await chatOrigin.LoginAsync(observerUsername, observerPassword, stop);
        await using var chat = chatOrigin.LiveAsync(new("room", room.Id, b.Id), stop).GetAsyncEnumerator(stop);
        await WaitFor(chat, BackendChange.Ready);
        await Expect("forbidden", async () =>
        {
            await using var forbidden = outsider.LiveAsync(new("room", room.Id, c.Id), stop).GetAsyncEnumerator(stop);
            await forbidden.MoveNextAsync();
        });
        await using var roomPresence = chatOrigin.ChatPresenceLiveAsync("room", room.Id, b.Id, hidden: true, stop: stop).GetAsyncEnumerator(stop);
        var roomRoster = new BackendChatPresenceRoster();
        roomRoster.Apply(await ReadChatPresence<BackendChatPresenceUpdate.Snapshot>(roomPresence));
        Require(roomRoster.Self?.AccountId == observer.Session!.Id, "The room presence snapshot lost its local member.");
        await using (var roomPeer = owner.ChatPresenceLiveAsync("room", room.Id, a.Id, stop: stop).GetAsyncEnumerator(stop))
        {
            var peer = await ReadChatPresence<BackendChatPresenceUpdate.Snapshot>(roomPeer);
            Require(peer.Self.AccountId == owner.Session!.Id && peer.Members.All(member => member.AccountId != roomRoster.Self!.AccountId),
                "The room roster exposed a hidden subscriber.");
            roomRoster.Apply(await ReadChatPresence<BackendChatPresenceUpdate.Changes>(roomPresence));
            Require(roomRoster.Members.Contains(peer.Self), "A remote room observer did not see the visible member join.");
        }
        await Expect("forbidden", async () =>
        {
            await using var forbidden = outsider.ChatPresenceLiveAsync("room", room.Id, c.Id, stop: stop).GetAsyncEnumerator(stop);
            await forbidden.MoveNextAsync();
        });
        await owner.SendChatAsync("room", room.Id, "live message", "live-room-chat", a.Id, stop);
        await WaitFor(chat, BackendChange.Chat);
        Require((await observer.ChatHistoryAsync("room", room.Id, b.Id, stop: stop)).Any(message => message.Body == "live message"),
            "The authorized live chat subscriber did not see the durable message.");
        await observer.LeaveAsync(room.Id, b.Id, stop);
        while (await roomPresence.MoveNextAsync())
            roomRoster.Apply(roomPresence.Current);
        Require(roomRoster.Self is null && roomRoster.Members.Count == 0, "Losing the room seat did not revoke its presence roster.");
        await owner.SendChatAsync("room", room.Id, "after seat is removed", "live-after-leave", a.Id, stop);
        while (await chat.MoveNextAsync())
            Require(chat.Current != BackendChange.Chat, "A removed seat kept receiving live chat signals.");

        await owner.LeaveAsync(room.Id, a.Id, stop);
        var stringRules = (await observer.ModesAsync(stop)).Single(mode => mode.Key == "arena").StringProperties;
        Require(stringRules is not null && stringRules["role"].SequenceEqual(["healer", "fighter", "scout"]) && stringRules["locale"].Length == 0,
            "The mode did not advertise its enum and free string rules.");
        var labels = new BackendMatchOptions
        {
            Labels = practice,
            NumericProperties = new Dictionary<string, double> { ["pace"] = 1.75 },
            NumericFilters = new Dictionary<string, BackendNumericRange> { ["pace"] = new(1.5, 2.0) },
            StringProperties = new Dictionary<string, string> { ["role"] = "healer", ["locale"] = "zh" },
            StringFilters = new Dictionary<string, string[]> { ["role"] = ["scout", "fighter"], ["locale"] = ["zh"] },
        };
        var waiting = await observer.MatchAsync("arena", "", b.Id, stop: stop, options: labels);
        Require(waiting.State == "queued", "Expected a waiting match.");
        var retry = labels with { StringFilters = new Dictionary<string, string[]> { ["locale"] = ["zh"], ["role"] = ["fighter", "scout", "fighter"] } };
        using var otherObserver = new BackendClient(host);
        await otherObserver.LoginAsync(observerUsername, observerPassword, stop);
        Require((await otherObserver.MatchAsync("arena", "", b.Id, stop: stop, options: retry)).Id == waiting.Id,
            "A reordered string filter created a different cross-host ticket.");
        await WaitFor(directory, BackendChange.Matchmaking);
        var teammate = labels with
        {
            StringProperties = new Dictionary<string, string> { ["role"] = "fighter", ["locale"] = "zh" },
            StringFilters = new Dictionary<string, string[]> { ["role"] = ["healer"] },
        };
        Require((await outsider.MatchAsync("arena", "", c.Id, stop: stop, options: teammate with { Labels = other })).State == "queued",
            "Incompatible labels matched.");
        await outsider.CancelMatchAsync(stop);
        var incompatible = teammate with { NumericProperties = new Dictionary<string, double> { ["pace"] = 2.1 } };
        Require((await owner.MatchAsync("arena", "", a.Id, stop: stop, options: incompatible)).State == "queued",
            "A numeric property outside the other ticket's range matched.");
        await owner.CancelMatchAsync(stop);
        var oneWay = teammate with { StringFilters = new Dictionary<string, string[]> { ["role"] = ["scout"] } };
        Require((await owner.MatchAsync("arena", "", a.Id, stop: stop, options: oneWay)).State == "queued",
            "An incoming ticket accepted only in one direction matched.");
        await owner.CancelMatchAsync(stop);
        var submitted = await owner.MatchAsync("arena", "", a.Id, stop: stop, options: teammate);
        Require(submitted.State is "queued" or "matched", $"Compatible ticket entered state {submitted.State}.");
        BackendMatch completed;
        do
        {
            await WaitFor(directory, BackendChange.Matchmaking);
            completed = await observer.CurrentMatchAsync(stop);
            Require(completed.Id == waiting.Id && (completed.State is "queued" or "matched"),
                $"The match signal led to another ticket or unexpected state {completed.State}.");
        }
        while (completed.State == "queued");
        var ownerMatch = await owner.CurrentMatchAsync(stop);
        Require(ownerMatch.Id == submitted.Id && ownerMatch.Grant is { } firstGrant &&
            completed.Grant is { } secondGrant && firstGrant.Room.Id == secondGrant.Room.Id &&
            firstGrant.Room.Labels?.GetValueOrDefault("purpose") == "practice",
            "The confirmed tickets did not share the room with their compatible labels.");
        var title = JsonSerializer.SerializeToElement($"Scout-{Guid.NewGuid():N}");
        var search = new BackendStorageQuery("title", title, Limit: 1);
        await owner.WriteStorageAsync("profile", "a", JsonSerializer.SerializeToElement(new { title }), stop: stop);
        var saved = await observer.WriteStorageAsync("profile", "b", JsonSerializer.SerializeToElement(new { title }), stop: stop);
        var found = await outsider.SearchStorageAsync("profile", search, "*", stop);
        Require(found.Objects.Length == 1 && found.Next is not null, "Public index omitted a cross-host match.");
        var rest = await outsider.SearchStorageAsync("profile", search with { After = found.Next }, "*", stop);
        Require(rest.Objects.Length == 1 && rest.Next is null && rest.Objects[0].OwnerId != found.Objects[0].OwnerId,
            "Public index cursor repeated or skipped an owner.");
        await observer.DeleteStorageAsync("profile", saved.Key, saved.Revision, stop);
        Require((await owner.SearchStorageAsync("profile", search, "*", stop)).Next is null,
            "Deleted objects remained in a cross-host index.");
        await Expect("forbidden", () => outsider.SearchStorageAsync("preferences", new("volume", Min: JsonSerializer.SerializeToElement(0)), "*", stop));
        using var preciseRange = JsonDocument.Parse("9007199254740993");
        using var preciseSave = JsonDocument.Parse("""{"audio":{"volume":9007199254740993}}""");
        var precise = await owner.WriteStorageAsync("preferences", "precise-volume", preciseSave.RootElement, stop: stop);
        var filtered = await owner.SearchStorageAsync("preferences", new(
            All: [new("volume", Min: preciseRange.RootElement)],
            Any: [new("volume", Value: preciseRange.RootElement), new("volume", Value: JsonSerializer.SerializeToElement(0))],
            Order: [new("volume", Descending: true)]), stop: stop);
        Require(filtered.Objects.Length == 1 && filtered.Objects[0].Value.GetProperty("audio").GetProperty("volume").GetRawText() == "9007199254740993",
            "The compound index query or its exact JSON value did not traverse the SDK.");
        await owner.DeleteStorageAsync("preferences", precise.Key, precise.Revision, stop);
        await CheckPresence(owner, observer, stop);
        await CheckDirectChatPresence(owner, observer, stop);
        Console.WriteLine("Matchmaking, room and chat updates, storage visibility, presence and channel rosters verified across hosts.");
    }

    private static async Task CheckPresence(BackendClient publisher, BackendClient subscriber, CancellationToken stop)
    {
        var publisherId = publisher.Session!.Id;
        await subscriber.AcceptFriendAsync(publisherId, stop);
        await subscriber.FollowPresenceAsync(publisherId, stop);
        await using var stream = subscriber.PresenceLiveAsync(stop).GetAsyncEnumerator(stop);
        Require(await stream.MoveNextAsync() && stream.Current is { IsSnapshot: true, Upsert: [{ Online: false }], Remove: [] } &&
            stream.Current.Upsert[0].AccountId == publisherId, "Presence baseline lost the followed account.");
        await publisher.SetPresenceStatusAsync("探索中", stop);
        Require(await stream.MoveNextAsync() && stream.Current is { IsSnapshot: false, Upsert: [{ Online: true, Text: "探索中" }], Remove: [] },
            "The status change did not cross hosts.");
        Require((await subscriber.FollowedPresenceAsync(stop)) is [{ Online: true, Text: "探索中" }],
            "The presence snapshot API disagreed with the stream.");
        await publisher.LeavePresenceAsync(stop);
        Require(await stream.MoveNextAsync() && stream.Current is { IsSnapshot: false, Upsert: [{ Online: false, Text: null }], Remove: [] },
            "Leaving presence did not clear the session's status.");
        await subscriber.UnfollowPresenceAsync(publisherId, stop);
        Require(await stream.MoveNextAsync() && stream.Current is { IsSnapshot: false, Upsert: [], Remove: [var removed] } && removed == publisherId,
            "Unfollow did not revoke the streamed status.");
    }

    private static async Task CheckDirectChatPresence(BackendClient publisher, BackendClient subscriber, CancellationToken stop)
    {
        var publisherId = publisher.Session!.Id;
        var subscriberId = subscriber.Session!.Id;
        await using var original = publisher.ChatPresenceLiveAsync("direct", subscriberId, stop: stop).GetAsyncEnumerator(stop);
        var initial = await ReadChatPresence<BackendChatPresenceUpdate.Snapshot>(original);
        await using var viewer = subscriber.ChatPresenceLiveAsync("direct", publisherId, stop: stop).GetAsyncEnumerator(stop);
        var roster = new BackendChatPresenceRoster();
        roster.Apply(await ReadChatPresence<BackendChatPresenceUpdate.Snapshot>(viewer));
        Require(roster.Self?.AccountId == subscriberId && roster.Members.Contains(initial.Self),
            "The opposite direct-chat address did not resolve to the same roster.");

        var originalRoster = new BackendChatPresenceRoster();
        originalRoster.Apply(initial);
        await using (var replacement = publisher.ChatPresenceLiveAsync("direct", subscriberId, stop: stop).GetAsyncEnumerator(stop))
        {
            Require((await ReadChatPresence<BackendChatPresenceUpdate.Snapshot>(replacement)).Self == initial.Self,
                "The replacement stream changed the existing presence ID.");
            while (await original.MoveNextAsync())
                originalRoster.Apply(original.Current);
            Require(originalRoster.Self is null, "The replaced subscription did not receive a terminal event.");
        }

        var departure = await ReadChatPresence<BackendChatPresenceUpdate.Changes>(viewer);
        Require(departure.Leaves.Contains(initial.Self), "The peer departure did not retain the same presence ID.");
        roster.Apply(departure);
        Require(roster.Members.All(member => member.Id != initial.Self.Id), "The roster kept a departed peer.");

        await subscriber.RemoveFriendAsync(publisherId, stop);
        roster.Apply(await ReadChatPresence<BackendChatPresenceUpdate.Revoked>(viewer));
        Require(roster.Self is null && roster.Members.Count == 0 && !await viewer.MoveNextAsync(),
            "Ending the friendship did not clear and close the direct-chat roster.");
    }

    private static async Task<T> ReadChatPresence<T>(IAsyncEnumerator<BackendChatPresenceUpdate> stream) where T : BackendChatPresenceUpdate
    {
        if (await stream.MoveNextAsync() && stream.Current is T update)
            return update;
        throw new InvalidOperationException($"The chat presence stream did not return {typeof(T).Name}.");
    }

    private static async Task<BackendCharacter> Register(BackendClient api, string name, CancellationToken stop,
        string? username = null, string? password = null)
    {
        username ??= Guid.NewGuid().ToString("N");
        password ??= Guid.NewGuid().ToString("N");
        await api.RegisterAsync(username, name, password, stop: stop);
        await api.LoginAsync(username, password, stop);
        return await api.CreateCharacterAsync(name, "vanguard", stop);
    }

    private static GameClient Dial(BackendGrant grant)
    {
        var client = new GameClient(new ClientOptions { AllowDirectIp = true });
        client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes());
        return client;
    }

    private static async Task StopRoomFeedAsync(IAsyncEnumerator<BackendRoomLobbyView> stream, CancellationTokenSource stop)
    {
        var pending = stream.MoveNextAsync();
        stop.Cancel();
        try { await pending; }
        catch (OperationCanceledException) { }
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
