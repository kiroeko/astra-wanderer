using System.Text.Json;

namespace Astra.Network;

public sealed record BackendPublicAccount(string Id, string DisplayName, bool Online);
public sealed record BackendPublicCharacter(string Id, string Name);
public sealed record BackendFriendRequest(string Id, string From, string To, string Name, DateTimeOffset CreatedAt);
public sealed record BackendSocialRelation(BackendPublicAccount Account, string State, DateTimeOffset CreatedAt, string? RequestId)
{
    public JsonElement? Metadata { get; init; }
}
public sealed record BackendSocialRelationPage(BackendSocialRelation[] Relations, string? NextCursor);
public sealed record BackendFriendSuggestionsPage(BackendPublicAccount[] Suggestions, string? NextCursor);
public sealed record BackendMessage(ulong Id, string SenderId, string SenderName, string Scope, string Channel,
    string Body, DateTimeOffset CreatedAt, DateTimeOffset? EditedAt);
public sealed record BackendChatPage(BackendMessage[] Messages, string? Older, string Newer);
public sealed record BackendAnnouncement(string Id, string Title, string Body);
public sealed record BackendGuildApplicationNotice(string? GuildName, string? DisplayName);
public sealed record BackendGuildBanNotice(string? GuildId, string? GuildName, DateTimeOffset? ExpiresAt);
public sealed record BackendNotification(ulong Id, string Kind, JsonElement Data, DateTimeOffset? ReadAt, DateTimeOffset CreatedAt)
{
    public BackendAnnouncement? ReadAnnouncement()
    {
        if (Kind != "announcement" || !TryReadPayload(out var payload) ||
            !payload.TryGetProperty("announcement_id", out var id) || id.ValueKind != JsonValueKind.String ||
            !payload.TryGetProperty("title", out var title) || title.ValueKind != JsonValueKind.String ||
            !payload.TryGetProperty("body", out var body) || body.ValueKind != JsonValueKind.String)
            return null;
        return new BackendAnnouncement(id.GetString()!, title.GetString()!, body.GetString()!);
    }

    public BackendGuildApplicationNotice? ReadGuildApplication()
    {
        if (Kind is not ("guild_application" or "guild_application_approved" or "guild_application_rejected") ||
            !TryReadPayload(out var payload))
            return null;
        return new BackendGuildApplicationNotice(OptionalText(payload, "guild_name"), OptionalText(payload, "display_name"));
    }

    public BackendGuildBanNotice? ReadGuildBan()
    {
        if (Kind != "guild_banned" || !TryReadPayload(out var payload))
            return null;
        var expiresAt = payload.TryGetProperty("expires_at", out var value) && value.ValueKind == JsonValueKind.String &&
            value.TryGetDateTimeOffset(out var expiry) ? expiry : (DateTimeOffset?)null;
        return new BackendGuildBanNotice(OptionalText(payload, "guild_id"), OptionalText(payload, "guild_name"), expiresAt);
    }

    private static string? OptionalText(JsonElement payload, string field) =>
        payload.TryGetProperty(field, out var value) && value.ValueKind == JsonValueKind.String ? value.GetString() : null;

    private bool TryReadPayload(out JsonElement payload)
    {
        payload = default;
        return Data.ValueKind == JsonValueKind.Object &&
            Data.TryGetProperty("format_version", out var version) && version.ValueKind == JsonValueKind.Number &&
            version.TryGetInt32(out var number) && number == 1 &&
            Data.TryGetProperty("data", out payload) && payload.ValueKind == JsonValueKind.Object;
    }
}
public sealed record BackendSeason(string Id, string Mode, string Name, DateTimeOffset StartsAt, DateTimeOffset EndsAt);
public sealed record BackendRank(string CharacterId, string Name, ulong Wins, ulong Rank);
public sealed record BackendLeaderboard(BackendRank[] Entries, string? NextCursor);

public sealed partial class BackendClient
{
    public Task<BackendPublicAccount[]> SearchAccountsAsync(string name, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPublicAccount[]>(HttpMethod.Get, $"v1/social/accounts?name={Uri.EscapeDataString(name)}", null, stop);

    public Task<BackendPublicAccount[]> LookupPublicAccountsAsync(IReadOnlyList<string> accounts, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPublicAccount[]>(HttpMethod.Post, "v1/social/accounts/lookup", new { AccountIds = accounts }, stop);

    public Task<BackendPublicAccount[]> FriendsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPublicAccount[]>(HttpMethod.Get, "v1/social/friends", null, stop);

    public Task<BackendPublicCharacter[]> FriendCharactersAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPublicCharacter[]>(HttpMethod.Get, $"v1/social/friends/{Uri.EscapeDataString(account)}/characters", null, stop);

    public Task<BackendFriendRequest[]> FriendRequestsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendFriendRequest[]>(HttpMethod.Get, "v1/social/friend-requests", null, stop);

    public Task<BackendSocialRelationPage> SocialRelationsAsync(string state, string after = "", int limit = 32,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendSocialRelationPage>(HttpMethod.Get, FormattableString.Invariant(
            $"v1/social/relations?state={Uri.EscapeDataString(state)}&after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    public Task<BackendFriendSuggestionsPage> FriendSuggestionsAsync(string after = "", int limit = 32,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendFriendSuggestionsPage>(HttpMethod.Get, FormattableString.Invariant(
            $"v1/social/friends/suggestions?after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    public Task RequestFriendAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, $"v1/social/friends/{Uri.EscapeDataString(account)}/request", null, stop);

    public Task RequestFriendsAsync(IReadOnlyList<string> accounts, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, "v1/social/friends/requests", new { AccountIds = accounts }, stop);

    public Task AcceptFriendAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, $"v1/social/friends/{Uri.EscapeDataString(account)}/accept", null, stop);

    public Task SetFriendMetadataAsync(string account, JsonElement metadata, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Put, $"v1/social/friends/{Uri.EscapeDataString(account)}/metadata", new { Metadata = metadata }, stop);

    public Task RemoveFriendRequestAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/social/friends/{Uri.EscapeDataString(account)}/request", null, stop);

    public Task RemoveFriendAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/social/friends/{Uri.EscapeDataString(account)}", null, stop);

    public Task RemoveFriendsAsync(IReadOnlyList<string> accounts, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, "v1/social/friends", new { AccountIds = accounts }, stop);

    public Task<BackendPublicAccount[]> BlocksAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPublicAccount[]>(HttpMethod.Get, "v1/social/blocks", null, stop);

    public Task BlockAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, $"v1/social/blocks/{Uri.EscapeDataString(account)}", null, stop);

    public Task BlockAccountsAsync(IReadOnlyList<string> accounts, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, "v1/social/blocks", new { AccountIds = accounts }, stop);

    public Task UnblockAsync(string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/social/blocks/{Uri.EscapeDataString(account)}", null, stop);

    public Task<BackendNotification[]> NotificationsAsync(bool unread, ulong after = 0, CancellationToken stop = default) =>
        AuthorizedAsync<BackendNotification[]>(HttpMethod.Get,
            FormattableString.Invariant($"v1/social/notifications?unread={(unread ? "true" : "false")}&after={after}"), null, stop);

    public Task ReadNotificationAsync(ulong id, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, FormattableString.Invariant($"v1/social/notifications/{id}/read"), null, stop);

    public Task DeleteNotificationsAsync(IReadOnlyList<ulong> ids, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, "v1/social/notifications", new { Ids = ids }, stop);

    public async Task<BackendMessage[]> ChatHistoryAsync(string scope, string channel, string character = "",
        CancellationToken stop = default) => (await ChatPageAsync(scope, channel, character, stop: stop)).Messages;

    public Task<BackendChatPage> ChatPageAsync(string scope, string channel, string character = "", string before = "",
        string after = "", int limit = 50, CancellationToken stop = default) =>
        AuthorizedAsync<BackendChatPage>(HttpMethod.Get, ChatPath(scope, channel, character) +
            FormattableString.Invariant($"&before={Uri.EscapeDataString(before)}&after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    public Task<BackendMessage> SendChatAsync(string scope, string channel, string body, string requestId,
        string character = "", CancellationToken stop = default) =>
        AuthorizedAsync<BackendMessage>(HttpMethod.Post, ChatPath(scope, channel, character), new { Body = body }, stop, requestId);

    public Task<BackendMessage> EditChatAsync(string scope, string channel, ulong id, string body,
        string character = "", CancellationToken stop = default) =>
        AuthorizedAsync<BackendMessage>(HttpMethod.Patch, ChatPath(scope, channel, character, id), new { Body = body }, stop);

    public Task WithdrawChatAsync(string scope, string channel, ulong id, string character = "", CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, ChatPath(scope, channel, character, id), null, stop);

    private static string ChatPath(string scope, string channel, string character, ulong? message = null)
    {
        var path = ChatChannelPath(scope, channel);
        if (message is { } id)
            path += FormattableString.Invariant($"/{id}");
        return $"{path}?character_id={Uri.EscapeDataString(character)}";
    }

    private static string ChatChannelPath(string scope, string channel) =>
        $"v1/chat/{Uri.EscapeDataString(scope)}/{Uri.EscapeDataString(channel)}";

    public Task<BackendSeason[]> SeasonsAsync(string mode, CancellationToken stop = default) =>
        AuthorizedAsync<BackendSeason[]>(HttpMethod.Get, $"v1/leaderboards/{Uri.EscapeDataString(mode)}/seasons", null, stop);

    public Task<BackendLeaderboard> LeaderboardAsync(string mode, string season = "", string after = "", CancellationToken stop = default) =>
        AuthorizedAsync<BackendLeaderboard>(HttpMethod.Get,
            $"v1/leaderboards/{Uri.EscapeDataString(mode)}?season={Uri.EscapeDataString(season)}&after={Uri.EscapeDataString(after)}", null, stop);

    public Task<BackendLeaderboard> LookupLeaderboardAsync(string mode, IReadOnlyList<string> characters, string season = "",
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendLeaderboard>(HttpMethod.Post,
            $"v1/leaderboards/{Uri.EscapeDataString(mode)}/lookup?season={Uri.EscapeDataString(season)}", new { CharacterIds = characters }, stop);

    public Task<BackendLeaderboard> LeaderboardAroundAsync(string mode, string character, string season = "", int limit = 11,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendLeaderboard>(HttpMethod.Get,
            FormattableString.Invariant($"v1/leaderboards/{Uri.EscapeDataString(mode)}/around/{Uri.EscapeDataString(character)}?season={Uri.EscapeDataString(season)}&limit={limit}"),
            null, stop);
}
