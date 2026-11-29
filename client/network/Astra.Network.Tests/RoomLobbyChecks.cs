using Astra.Network;

internal static class RoomLobbyChecks
{
    public static async Task RunAsync()
    {
        var snapshot = Snapshot(4, Room("a"), Room("b"));
        var update = ("rooms_patch", $$"""{"revision":5,"upsert":[{{Room("b", 1)}}]}""");
        var membership = ("rooms_patch", $$"""
            {"revision":6,"upsert":[{{Room("c")}}],"remove":["a"],"order":["c","b"]}
            """);
        var views = await ReadAsync(snapshot, update, update, membership, Snapshot(9, Room("d")));
        Check(views.Select(view => view.Revision).SequenceEqual(new ulong[] {4, 5, 6, 9}),
            "The room lobby did not ignore a duplicate or accept a fresh baseline across a revision gap.");
        Check(views[0].Rooms is [{ Id: "a" }, { Id: "b", Connected: 0 }] &&
            views[1].Rooms is [{ Id: "a" }, { Id: "b", Connected: 1 }] &&
            views[2].Rooms is [{ Id: "c" }, { Id: "b", Connected: 1 }] &&
            views[3].Rooms is [{ Id: "d" }], "The public room view was not replaced or patched atomically in server order.");

        var reconnected = await ReadAsync(Snapshot(1));
        Check(reconnected is [{ Revision: 1, Rooms.Count: 0 }],
            "A new connection did not accept a fresh server's empty baseline.");
        await ExpectInvalidAsync(update);
        await ExpectInvalidAsync(snapshot, ("rooms_patch", """{"revision":8,"remove":["a"],"order":["b"]}"""));
        await ExpectInvalidAsync(snapshot, ("rooms_patch", """{"revision":5,"remove":["a"],"order":["a"]}"""));
        await ExpectInvalidAsync(Snapshot(1, Room("private", hidden: true)));
        Console.WriteLine("Room lobby snapshots, incremental updates, and reconnect baselines passed.");
    }

    private static (string Event, string Data) Snapshot(int revision, params string[] rooms) =>
        ("rooms_snapshot", $$"""{"revision":{{revision}},"rooms":[{{string.Join(",", rooms)}}]}""");

    private static string Room(string id, int connected = 0, bool hidden = false) => $$"""
        {"id":"{{id}}","name":"{{id}}","mode":"arena","node":{"id":"node"},"capacity":2,
         "connected":{{connected}},"unlisted":{{(hidden ? "true" : "false")}}}
        """.ReplaceLineEndings(" ");

    private static async Task<List<BackendRoomLobbyView>> ReadAsync(params (string Event, string Data)[] events)
    {
        using var reader = new StringReader(string.Concat(events.Select(eventData =>
            $": ping\n\nevent: {eventData.Event}\ndata: {eventData.Data}\n\n")));
        var views = new List<BackendRoomLobbyView>();
        await foreach (var view in BackendClient.ReadRoomLobbyAsync(reader))
            views.Add(view);
        return views;
    }

    private static async Task ExpectInvalidAsync(params (string Event, string Data)[] events)
    {
        try { await ReadAsync(events); }
        catch (InvalidDataException) { return; }
        throw new InvalidOperationException("An invalid room lobby stream was accepted.");
    }

    private static void Check(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
