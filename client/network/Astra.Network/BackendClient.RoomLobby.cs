using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendRoomLobbyView(ulong Revision, IReadOnlyList<BackendRoom> Rooms);

public sealed partial class BackendClient
{
    private sealed record RoomLobbySnapshot(ulong Revision, BackendRoom[] Rooms);
    private sealed record RoomLobbyPatch(ulong Revision, BackendRoom[]? Upsert, string[]? Remove, string[]? Order);

    /// <summary>Observe the public room list. Each connection begins with a fresh snapshot.</summary>
    public async IAsyncEnumerable<BackendRoomLobbyView> WatchPublicRoomsAsync(BackendRoomQuery? query = null,
        [EnumeratorCancellation] CancellationToken stop = default)
    {
        var path = query is null ? "v1/rooms/live" : RoomSearchPath("v1/rooms/live", query);
        using var response = await OpenEventStreamAsync(path, stop);
        using var reader = new StreamReader(await response.Content.ReadAsStreamAsync(stop));
        await foreach (var view in ReadRoomLobbyAsync(reader, stop))
            yield return view;
    }

    internal static async IAsyncEnumerable<BackendRoomLobbyView> ReadRoomLobbyAsync(TextReader reader,
        [EnumeratorCancellation] CancellationToken stop = default)
    {
        BackendRoomLobbyView? view = null;
        string? kind = null;
        string? data = null;
        using var idle = CancellationTokenSource.CreateLinkedTokenSource(stop);
        while (true)
        {
            // The server sends keepalives every twelve seconds.
            idle.CancelAfter(TimeSpan.FromSeconds(35));
            var line = await reader.ReadLineAsync(idle.Token);
            idle.CancelAfter(Timeout.InfiniteTimeSpan);
            if (line is null)
                yield break;
            if (line.StartsWith("event: ", StringComparison.Ordinal))
                kind = line[7..];
            else if (line.StartsWith("data: ", StringComparison.Ordinal))
                data = data is null ? line[6..] : data + "\n" + line[6..];
            else if (line.Length == 0)
            {
                var next = kind switch
                {
                    "rooms_snapshot" => ApplyRoomLobbySnapshot(view, data),
                    "rooms_patch" => ApplyRoomLobbyPatch(view, data),
                    _ => null,
                };
                kind = null;
                data = null;
                if (next is not null)
                {
                    view = next;
                    yield return view;
                }
            }
        }
    }

    private static BackendRoomLobbyView? ApplyRoomLobbySnapshot(BackendRoomLobbyView? view, string? data)
    {
        var snapshot = data is null ? null : JsonSerializer.Deserialize<RoomLobbySnapshot>(data, JsonOptions);
        if (snapshot is not { Revision: > 0, Rooms: { Length: <= 256 } rooms } ||
            rooms.Any(item => !IsPublicRoom(item)) || rooms.Select(room => room.Id).Distinct(StringComparer.Ordinal).Count() != rooms.Length)
            throw new InvalidDataException("Invalid room lobby snapshot.");
        return view is null || snapshot.Revision > view.Revision
            ? new(snapshot.Revision, Array.AsReadOnly(rooms)) : null;
    }

    private static BackendRoomLobbyView? ApplyRoomLobbyPatch(BackendRoomLobbyView? view, string? data)
    {
        var patch = data is null ? null : JsonSerializer.Deserialize<RoomLobbyPatch>(data, JsonOptions);
        if (patch is not { Revision: > 0 } || view is null)
            throw new InvalidDataException("A room lobby patch requires a valid snapshot and revision.");
        if (patch.Revision <= view.Revision)
            return null;
        if (patch.Revision != view.Revision + 1)
            throw new InvalidDataException("The room lobby patch skipped a revision.");

        var rooms = view.Rooms.ToDictionary(room => room.Id, StringComparer.Ordinal);
        var changed = new HashSet<string>(StringComparer.Ordinal);
        foreach (var id in patch.Remove ?? [])
            if (string.IsNullOrEmpty(id) || !changed.Add(id) || !rooms.Remove(id))
                throw new InvalidDataException("Invalid room lobby removal.");
        foreach (var room in patch.Upsert ?? [])
        {
            if (!IsPublicRoom(room) || !changed.Add(room.Id))
                throw new InvalidDataException("Invalid room lobby upsert.");
            rooms[room.Id] = room;
        }
        var order = patch.Order ?? view.Rooms.Select(room => room.Id).ToArray();
        if (order.Length != rooms.Count || order.Length > 256 || order.Any(id => string.IsNullOrEmpty(id) || !rooms.ContainsKey(id)) ||
            order.Distinct(StringComparer.Ordinal).Count() != order.Length)
            throw new InvalidDataException("Invalid room lobby order.");
        return new(patch.Revision, Array.AsReadOnly(order.Select(id => rooms[id]).ToArray()));
    }

    private static bool IsPublicRoom(BackendRoom? room) =>
        room is { Id.Length: > 0, Node: not null, Personal: false, Unlisted: false };
}
