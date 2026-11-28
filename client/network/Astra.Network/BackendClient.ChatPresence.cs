using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendChatPresenceMember(string Id, string AccountId, string DisplayName);

public enum BackendChatDeliveryMode { Persistent, Temporary }

public sealed record BackendChatDelivery(ulong Sequence, bool Persistent, BackendMessage Message);

public sealed record BackendChatSendReceipt(bool Persistent, ulong MessageId, ulong Sequence);

public abstract record BackendChatPresenceUpdate
{
    public sealed record Snapshot(BackendChatPresenceMember Self, BackendChatPresenceMember[] Members) : BackendChatPresenceUpdate
    {
        public string? SubscriptionId { get; init; }
        public string? Delivery { get; init; }
    }
    public sealed record Changes(BackendChatPresenceMember[] Joins, BackendChatPresenceMember[] Leaves) : BackendChatPresenceUpdate;
    public sealed record Messages(BackendChatDelivery[] Entries) : BackendChatPresenceUpdate;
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
    public IAsyncEnumerable<BackendChatPresenceUpdate> ChatPresenceLiveAsync(string scope, string channel, string character = "", bool hidden = false,
        CancellationToken stop = default) => WatchChatPresence(scope, channel, character, hidden, null, stop);

    /// <summary>Watch ordered live messages and the channel roster on the same connection.</summary>
    public IAsyncEnumerable<BackendChatPresenceUpdate> ChatChannelLiveAsync(string scope, string channel, BackendChatDeliveryMode delivery,
        string character = "", bool hidden = false, CancellationToken stop = default) =>
        WatchChatPresence(scope, channel, character, hidden, delivery switch
        {
            BackendChatDeliveryMode.Persistent => "persistent",
            BackendChatDeliveryMode.Temporary => "temporary",
            _ => throw new ArgumentOutOfRangeException(nameof(delivery))
        }, stop);

    /// <summary>Send using the mode chosen by this connection's snapshot.</summary>
    public Task<BackendChatSendReceipt> SendChatChannelAsync(string scope, string channel, string subscriptionId, string body, string requestId,
        string character = "", CancellationToken stop = default) =>
        AuthorizedAsync<BackendChatSendReceipt>(HttpMethod.Post,
            $"{ChatChannelPath(scope, channel)}/presence/messages?character_id={Uri.EscapeDataString(character)}",
            new { SubscriptionId = subscriptionId, Body = body }, stop, requestId);

    private async IAsyncEnumerable<BackendChatPresenceUpdate> WatchChatPresence(string scope, string channel, string character,
        bool hidden, string? delivery, [EnumeratorCancellation] CancellationToken stop)
    {
        var path = $"{ChatChannelPath(scope, channel)}/presence/live?character_id={Uri.EscapeDataString(character)}";
        if (hidden)
            path += "&hidden=true";
        if (delivery is not null)
            path += $"&delivery={delivery}";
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
                        if (delivery is not null && (snapshot.Delivery != delivery || string.IsNullOrEmpty(snapshot.SubscriptionId)))
                            throw new InvalidDataException("The chat channel snapshot is missing its subscription.");
                        yield return snapshot with { Members = snapshot.Members ?? [] };
                        break;
                    case "members":
                        var changes = ReadChatPresence<BackendChatPresenceUpdate.Changes>(data);
                        yield return changes with { Joins = changes.Joins ?? [], Leaves = changes.Leaves ?? [] };
                        break;
                    case "messages" when delivery is not null:
                        var messages = ReadChatPresence<ChatDeliveryPayload>(data);
                        yield return new BackendChatPresenceUpdate.Messages(messages.Messages ?? []);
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

    private sealed record ChatDeliveryPayload(BackendChatDelivery[] Messages);

    private static T ReadChatPresence<T>(string? data) where T : class =>
        data is not null && JsonSerializer.Deserialize<T>(data, JsonOptions) is { } update ? update :
            throw new InvalidDataException("The chat presence event is missing its payload.");
}
