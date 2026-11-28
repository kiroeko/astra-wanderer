using System.Net.Http.Headers;
using System.Runtime.CompilerServices;

namespace Astra.Network;

public sealed record BackendChatSubscription(string Scope, string Channel, string CharacterId = "");
public enum BackendChange { Ready, Rooms, Notifications, Matchmaking, Chat }

public sealed record BackendRoomQuery(string Mode = "", string Sort = "", int Limit = 256, int Offset = 0, int MinSeats = 0,
    IReadOnlyDictionary<string, string>? Labels = null);

public sealed partial class BackendClient
{
    public Task<BackendRoom[]> SearchRoomsAsync(BackendRoomQuery query, CancellationToken stop = default)
    {
        var path = FormattableString.Invariant($"v1/rooms?mode={Uri.EscapeDataString(query.Mode)}&sort={Uri.EscapeDataString(query.Sort)}&limit={query.Limit}&offset={query.Offset}&min_seats={query.MinSeats}");
        if (query.Labels is not null)
            foreach (var (key, value) in query.Labels)
                path += $"&label.{Uri.EscapeDataString(key)}={Uri.EscapeDataString(value)}";
        return AuthorizedAsync<BackendRoom[]>(HttpMethod.Get, path, null, stop);
    }

    /// <summary>Wait for invalidations and fetch the affected state with the existing API.</summary>
    public async IAsyncEnumerable<BackendChange> LiveAsync(BackendChatSubscription? chat = null,
        [EnumeratorCancellation] CancellationToken stop = default)
    {
        var path = chat is null ? "v1/live" : $"v1/live?scope={Uri.EscapeDataString(chat.Scope)}" +
            $"&channel={Uri.EscapeDataString(chat.Channel)}&character_id={Uri.EscapeDataString(chat.CharacterId)}";
        using var response = await OpenEventStreamAsync(path, stop);
        using var reader = new StreamReader(await response.Content.ReadAsStreamAsync(stop));
        BackendChange? pending = null;
        while (await reader.ReadLineAsync(stop) is { } line)
        {
            if (line.Length == 0 && pending is { } change)
            {
                yield return change;
                pending = null;
            }
            else if (line.StartsWith("event: ", StringComparison.Ordinal))
                pending = line[7..] switch
                {
                    "ready" => BackendChange.Ready,
                    "rooms" => BackendChange.Rooms,
                    "notifications" => BackendChange.Notifications,
                    "matchmaking" => BackendChange.Matchmaking,
                    "chat" => BackendChange.Chat,
                    _ => null,
                };
        }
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
