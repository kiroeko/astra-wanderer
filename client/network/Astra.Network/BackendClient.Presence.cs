using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendPresence(string AccountId, bool Online, string? Text = null);

/// <summary>Clear the local view on a snapshot, then apply the upserts and removals.</summary>
public sealed record BackendPresenceUpdate(bool IsSnapshot, BackendPresence[] Upsert, string[] Remove);

public sealed partial class BackendClient
{
    public Task<BackendPresence[]> FollowedPresenceAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPresence[]>(HttpMethod.Get, "v1/presence/follows", null, stop);

    public Task FollowPresenceAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Put, $"v1/presence/follows/{Uri.EscapeDataString(account)}", null, stop);

    public Task UnfollowPresenceAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/presence/follows/{Uri.EscapeDataString(account)}", null, stop);

    public Task SetPresenceStatusAsync(string text, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Put, "v1/presence/status", new { Text = text }, stop);

    public Task LeavePresenceAsync(CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, "v1/presence", null, stop);

    /// <summary>Subscribe to the current game's login session. Open a new stream after a disconnect.</summary>
    public async IAsyncEnumerable<BackendPresenceUpdate> PresenceLiveAsync([EnumeratorCancellation] CancellationToken stop = default)
    {
        using var response = await OpenEventStreamAsync("v1/presence/live", stop);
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
                if (data is not null && ReadPresenceUpdate(kind, data) is { } update)
                    yield return update;
                kind = null;
                data = null;
            }
        }
    }

    private static BackendPresenceUpdate? ReadPresenceUpdate(string? kind, string data)
    {
        if (kind == "presence_snapshot")
        {
            var snapshot = JsonSerializer.Deserialize<PresenceSnapshot>(data, JsonOptions);
            var accounts = snapshot?.Accounts ?? throw new InvalidDataException("Missing the presence snapshot.");
            return new(true, accounts, []);
        }
        if (kind != "presence_delta")
            return null;
        var delta = JsonSerializer.Deserialize<PresenceDelta>(data, JsonOptions)
            ?? throw new InvalidDataException("Missing the presence delta.");
        return new(false, delta.Upsert ?? [], delta.Remove ?? []);
    }

    private sealed record PresenceSnapshot(BackendPresence[] Accounts);
    private sealed record PresenceDelta(BackendPresence[]? Upsert, string[]? Remove);
}
