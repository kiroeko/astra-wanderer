using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendRealtimeStream(string Id, string Kind, string Key, DateTimeOffset ExpiresAt);
public sealed record BackendRealtimeStreamMember(string Id, string AccountId, string DisplayName, string Status, bool Hidden);
public sealed record BackendRealtimeStreamCursor(string Presence, long Sequence);

public abstract record BackendRealtimeStreamUpdate
{
    public sealed record Snapshot(BackendRealtimeStream Stream, BackendRealtimeStreamMember Self,
        BackendRealtimeStreamMember[] Members, long Cursor, bool Resumed) : BackendRealtimeStreamUpdate;
    public sealed record Roster(BackendRealtimeStreamMember Self, BackendRealtimeStreamMember[] Members) : BackendRealtimeStreamUpdate;
    public sealed record Message(string Kind, string Delivery, long Sequence, string? Text, byte[]? Data) : BackendRealtimeStreamUpdate;
    public sealed record Gap(long After, long Cursor) : BackendRealtimeStreamUpdate;
    public sealed record Revoked : BackendRealtimeStreamUpdate;
}

public sealed partial class BackendClient
{
    /// <summary>Watch a stream supplied by a game feature. A cursor can resume a recent reliable sequence for the same login.</summary>
    public async IAsyncEnumerable<BackendRealtimeStreamUpdate> WatchRealtimeStreamAsync(string stream, bool hidden = false,
        BackendRealtimeStreamCursor? resume = null, [EnumeratorCancellation] CancellationToken stop = default)
    {
        var path = $"{RealtimeStreamPath(stream)}/live?hidden={(hidden ? "true" : "false")}";
        if (resume is not null)
        {
            ArgumentOutOfRangeException.ThrowIfNegative(resume.Sequence);
            path += FormattableString.Invariant($"&presence={Uri.EscapeDataString(resume.Presence)}&after={resume.Sequence}");
        }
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
                switch (kind)
                {
                    case "snapshot":
                        var snapshot = ReadStreamUpdate<BackendRealtimeStreamUpdate.Snapshot>(data);
                        if (snapshot.Stream is null || snapshot.Stream.Id != stream || snapshot.Self is null || snapshot.Members is null || snapshot.Cursor < 0)
                            throw new InvalidDataException("The realtime stream snapshot is invalid.");
                        yield return snapshot;
                        break;
                    case "members":
                        var roster = ReadStreamUpdate<RealtimeRoster>(data);
                        if (roster.Self is null || roster.Members is null)
                            throw new InvalidDataException("The realtime stream roster is invalid.");
                        yield return new BackendRealtimeStreamUpdate.Roster(roster.Self, roster.Members);
                        break;
                    case "message":
                        var message = ReadStreamUpdate<BackendRealtimeStreamUpdate.Message>(data);
                        if (string.IsNullOrEmpty(message.Kind) || message.Delivery is not ("reliable" or "latest") || message.Sequence < 1 ||
                            (message.Text is null) == (message.Data is null))
                            throw new InvalidDataException("The realtime stream message is invalid.");
                        yield return message;
                        break;
                    case "gap":
                        var gap = ReadStreamUpdate<BackendRealtimeStreamUpdate.Gap>(data);
                        if (gap.After < 0 || gap.Cursor <= gap.After)
                            throw new InvalidDataException("The realtime stream gap is invalid.");
                        yield return gap;
                        break;
                    case "revoked":
                        yield return new BackendRealtimeStreamUpdate.Revoked();
                        yield break;
                }
                kind = null;
                data = null;
            }
        }
    }

    public Task SetRealtimeStreamMemberAsync(string stream, string presence, string status, bool hidden, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Put, $"{RealtimeStreamPath(stream)}/members/{Uri.EscapeDataString(presence)}",
            new { Status = status, Hidden = hidden }, stop);

    public Task LeaveRealtimeStreamAsync(string stream, string presence, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"{RealtimeStreamPath(stream)}/members/{Uri.EscapeDataString(presence)}", null, stop);

    private static string RealtimeStreamPath(string stream) => $"v1/streams/{Uri.EscapeDataString(stream)}";

    private static T ReadStreamUpdate<T>(string? data) =>
        data is not null && JsonSerializer.Deserialize<T>(data, JsonOptions) is { } update ? update :
            throw new InvalidDataException("The realtime stream event is missing its payload.");

    private sealed record RealtimeRoster(BackendRealtimeStreamMember Self, BackendRealtimeStreamMember[] Members);
}
