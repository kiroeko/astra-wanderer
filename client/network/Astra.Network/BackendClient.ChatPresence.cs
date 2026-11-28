using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendChatPresenceMember(string Id, string AccountId, string DisplayName);

public abstract record BackendChatPresenceUpdate
{
    public sealed record Snapshot(BackendChatPresenceMember Self, BackendChatPresenceMember[] Members) : BackendChatPresenceUpdate;
    public sealed record Changes(BackendChatPresenceMember[] Joins, BackendChatPresenceMember[] Leaves) : BackendChatPresenceUpdate;
    public sealed record Revoked : BackendChatPresenceUpdate;
}

/// <summary>Projects one stream's current roster. Clear it when the stream ends or a different channel is opened.</summary>
public sealed class BackendChatPresenceRoster
{
    private readonly Dictionary<string, BackendChatPresenceMember> _members = new(StringComparer.Ordinal);

    public BackendChatPresenceMember? Self { get; private set; }
    public IReadOnlyCollection<BackendChatPresenceMember> Members => _members.Values;

    public void Apply(BackendChatPresenceUpdate update)
    {
        switch (update)
        {
            case BackendChatPresenceUpdate.Snapshot snapshot:
                Clear();
                Self = snapshot.Self;
                foreach (var member in snapshot.Members)
                    _members[member.Id] = member;
                break;
            case BackendChatPresenceUpdate.Changes changes:
                foreach (var member in changes.Leaves)
                    _members.Remove(member.Id);
                foreach (var member in changes.Joins)
                {
                    _members[member.Id] = member;
                    if (Self?.Id == member.Id)
                        Self = member;
                }
                break;
            case BackendChatPresenceUpdate.Revoked:
                Clear();
                break;
        }
    }

    public void Clear()
    {
        Self = null;
        _members.Clear();
    }
}

public sealed partial class BackendClient
{
    /// <summary>Join a chat presence stream, optionally without appearing in other viewers' rosters.</summary>
    public async IAsyncEnumerable<BackendChatPresenceUpdate> ChatPresenceLiveAsync(string scope, string channel, string character = "", bool hidden = false,
        [EnumeratorCancellation] CancellationToken stop = default)
    {
        var path = $"{ChatChannelPath(scope, channel)}/presence/live?character_id={Uri.EscapeDataString(character)}";
        if (hidden)
            path += "&hidden=true";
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
                        var snapshot = ReadChatPresence<BackendChatPresenceUpdate.Snapshot>(data);
                        if (snapshot.Self is null)
                            throw new InvalidDataException("The chat presence snapshot is missing the local member.");
                        yield return snapshot with { Members = snapshot.Members ?? [] };
                        break;
                    case "members":
                        var changes = ReadChatPresence<BackendChatPresenceUpdate.Changes>(data);
                        yield return changes with { Joins = changes.Joins ?? [], Leaves = changes.Leaves ?? [] };
                        break;
                    case "revoked":
                        yield return new BackendChatPresenceUpdate.Revoked();
                        yield break;
                }
                kind = null;
                data = null;
            }
        }
    }

    private static T ReadChatPresence<T>(string? data) where T : BackendChatPresenceUpdate =>
        data is not null && JsonSerializer.Deserialize<T>(data, JsonOptions) is { } update ? update :
            throw new InvalidDataException("The chat presence event is missing its payload.");
}
