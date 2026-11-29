using System.Net.Http.Headers;
using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendChatSubscription(string Scope, string Channel, string CharacterId = "");
public enum BackendChange { Ready, Rooms, Notifications, Matchmaking, Chat }
public sealed record BackendOnlineNotification(string Kind, JsonElement Data, DateTimeOffset CreatedAt);

public abstract record BackendLiveEvent
{
    public sealed record Change(BackendChange Kind) : BackendLiveEvent;
    public sealed record OnlineNotifications(BackendOnlineNotification[] Notifications) : BackendLiveEvent;
}


public sealed record BackendRoomQuery(string Mode = "", string Sort = "", int Limit = 256, int Offset = 0, int MinSeats = 0,
    IReadOnlyDictionary<string, string>? Labels = null);
public sealed record BackendRoomPage(BackendRoom[] Rooms, string? Next);

public sealed partial class BackendClient
{
    public Task<BackendRoom[]> SearchRoomsAsync(BackendRoomQuery query, CancellationToken stop = default) =>
        AuthorizedAsync<BackendRoom[]>(HttpMethod.Get, RoomSearchPath("v1/rooms", query), null, stop);

    public Task<BackendRoom[]> SearchPublicRoomsAsync(BackendRoomQuery? query = null, CancellationToken stop = default) =>
        AuthorizedAsync<BackendRoom[]>(HttpMethod.Get, query is null ? "v1/rooms?public_only=true" :
            RoomSearchPath("v1/rooms", query) + "&public_only=true", null, stop);

    /// <summary>Read a page ordered by room ID or by name and ID. Use the same filters for the next cursor.</summary>
    public Task<BackendRoomPage> SearchRoomPageAsync(BackendRoomQuery query, string? after = null, CancellationToken stop = default)
    {
        if (query.Offset != 0)
            throw new ArgumentException("Cursor pagination cannot use an offset.", nameof(query));
        var path = RoomSearchPath("v1/rooms/page", query, includeOffset: false);
        if (!string.IsNullOrEmpty(after))
            path += $"&after={Uri.EscapeDataString(after)}";
        return AuthorizedAsync<BackendRoomPage>(HttpMethod.Get, path, null, stop);
    }

    private static string RoomSearchPath(string endpoint, BackendRoomQuery query, bool includeOffset = true)
    {
        var path = FormattableString.Invariant($"{endpoint}?mode={Uri.EscapeDataString(query.Mode)}&sort={Uri.EscapeDataString(query.Sort)}&limit={query.Limit}&min_seats={query.MinSeats}");
        if (includeOffset)
            path += FormattableString.Invariant($"&offset={query.Offset}");
        if (query.Labels is not null)
            foreach (var (key, value) in query.Labels)
                path += $"&label.{Uri.EscapeDataString(key)}={Uri.EscapeDataString(value)}";
        return path;
    }

    /// <summary>Wait for invalidations and fetch the affected state with the existing API.</summary>
    public async IAsyncEnumerable<BackendChange> LiveAsync(BackendChatSubscription? chat = null,
        [EnumeratorCancellation] CancellationToken stop = default, bool roomChanges = true)
    {
        await foreach (var update in LiveEventsAsync(chat, stop: stop, roomChanges: roomChanges))
        {
            if (update is BackendLiveEvent.Change change)
                yield return change.Kind;
        }
    }

    /// <summary>Observe invalidations and optionally consume notifications sent while this subscription is active.</summary>
    public async IAsyncEnumerable<BackendLiveEvent> LiveEventsAsync(BackendChatSubscription? chat = null,
        bool onlineNotifications = false, [EnumeratorCancellation] CancellationToken stop = default, bool roomChanges = true)
    {
        var path = chat is null ? "v1/live" : $"v1/live?scope={Uri.EscapeDataString(chat.Scope)}" +
            $"&channel={Uri.EscapeDataString(chat.Channel)}&character_id={Uri.EscapeDataString(chat.CharacterId)}";
        if (onlineNotifications)
            path += chat is null ? "?online_notifications=true" : "&online_notifications=true";
        if (!roomChanges)
            path += path.Contains('?') ? "&rooms=false" : "?rooms=false";
        using var response = await OpenEventStreamAsync(path, stop);
        using var reader = new StreamReader(await response.Content.ReadAsStreamAsync(stop));
        string? kind = null;
        string? data = null;
        while (await reader.ReadLineAsync(stop) is { } line)
        {
            if (line.StartsWith("event: ", StringComparison.Ordinal))
                kind = line[7..];
            else if (line.StartsWith("data: ", StringComparison.Ordinal))
                data = line[6..];
            else if (line.Length == 0)
            {
                BackendChange? change = kind switch
                {
                    "ready" => BackendChange.Ready,
                    "rooms" => BackendChange.Rooms,
                    "notifications" => BackendChange.Notifications,
                    "matchmaking" => BackendChange.Matchmaking,
                    "chat" => BackendChange.Chat,
                    _ => null,
                };
                if (change is { } value)
                    yield return new BackendLiveEvent.Change(value);
                else if (onlineNotifications && kind == "online_notifications")
                    yield return ReadOnlineNotifications(data);
                kind = null;
                data = null;
            }
        }
    }

    private static BackendLiveEvent.OnlineNotifications ReadOnlineNotifications(string? data)
    {
        var update = data is null ? null : JsonSerializer.Deserialize<BackendLiveEvent.OnlineNotifications>(data, JsonOptions);
        if (update?.Notifications is not { Length: > 0 } items ||
            items.Any(item => item is null || string.IsNullOrWhiteSpace(item.Kind) ||
                item.Data.ValueKind != JsonValueKind.Object || item.CreatedAt == default))
            throw new InvalidDataException("The online notification event has an invalid payload.");
        return update;
    }

    private async Task<HttpResponseMessage> OpenEventStreamAsync(string path, CancellationToken stop)
    {
        BackendSession session;
        await _sessionLock.WaitAsync(stop);
        try { session = await ActiveSessionAsync(stop); }
        finally { _sessionLock.Release(); }

        using var request = new HttpRequestMessage(HttpMethod.Get, path);
        request.Headers.Authorization = new AuthenticationHeaderValue("Bearer", session.AccessToken);
        request.Headers.Accept.Add(new MediaTypeWithQualityHeaderValue("text/event-stream"));
        var response = await _http.SendAsync(request, HttpCompletionOption.ResponseHeadersRead, stop);
        try
        {
            await EnsureSuccessAsync(response, stop);
            if (response.Content.Headers.ContentType?.MediaType != "text/event-stream")
                throw new InvalidDataException("Expected the Astra event stream.");
            return response;
        }
        catch
        {
            response.Dispose();
            throw;
        }
    }
}
