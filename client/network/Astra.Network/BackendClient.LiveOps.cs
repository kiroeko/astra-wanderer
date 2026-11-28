using System.Text.Json;

namespace Astra.Network;

public sealed record BackendGuildMember(string AccountId, string DisplayName, string Role);
public sealed record BackendGuild(string Id, string Name, string OwnerId, bool Open, int Size, BackendGuildMember[]? Members);
public sealed record BackendTournament(string Id, string Mode, string Name, DateTimeOffset StartsAt, DateTimeOffset EndsAt,
    long RewardGold, BackendItem RewardItem, string? Winner, DateTimeOffset? SettledAt, string? SeriesId,
    uint MaxEntrants, uint MaxAttempts, ulong EntrantCount);
public sealed record BackendTournamentRank(string CharacterId, string Name, ulong Wins, ulong Rank,
    ulong AttemptsUsed, ulong MaxAttempts, uint ExtraAttempts);
public sealed record BackendTournamentEntry(string CharacterId, DateTimeOffset JoinedAt, ulong Wins,
    ulong AttemptsUsed, ulong MaxAttempts, uint ExtraAttempts);
public sealed record BackendConfig(string Id, string Key, DateTimeOffset EffectiveAt, int RolloutPercent, uint FormatVersion, JsonElement Value, bool Default = false);

public sealed partial class BackendClient
{
    public Task<BackendGuild[]> GuildsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuild[]>(HttpMethod.Get, "v1/guilds", null, stop);

    public async Task<BackendGuild?> CurrentGuildAsync(CancellationToken stop = default) =>
        (await AuthorizedAsync<GuildResponse>(HttpMethod.Get, "v1/guilds/current", null, stop)).Guild;

    public Task<BackendGuild> CreateGuildAsync(string name, bool open, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuild>(HttpMethod.Post, "v1/guilds", new { Name = name, Open = open }, stop);

    public Task<BackendGuild> JoinGuildAsync(string guild, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuild>(HttpMethod.Post, $"v1/guilds/{Uri.EscapeDataString(guild)}/join", null, stop);

    public async Task InviteToGuildAsync(string guild, string account, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Post, $"v1/guilds/{Uri.EscapeDataString(guild)}/invites", new { AccountId = account }, stop);

    public async Task LeaveGuildAsync(string guild, CancellationToken stop = default)
    {
        var account = Session?.Id ?? "";
        await AuthorizedAsync<object>(HttpMethod.Delete, $"v1/guilds/{Uri.EscapeDataString(guild)}/members/{Uri.EscapeDataString(account)}", null, stop);
    }

    public Task<BackendTournament[]> TournamentsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournament[]>(HttpMethod.Get, "v1/tournaments", null, stop);

    public async Task EnterTournamentAsync(string tournament, string character, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Post, $"v1/tournaments/{Uri.EscapeDataString(tournament)}/entries",
            new { CharacterId = character }, stop);

    public Task<BackendTournamentRank[]> TournamentBoardAsync(string tournament, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentRank[]>(HttpMethod.Get, $"v1/tournaments/{Uri.EscapeDataString(tournament)}/leaderboard", null, stop);

    public Task<BackendTournamentEntry> TournamentEntryAsync(string tournament, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentEntry>(HttpMethod.Get,
            $"v1/tournaments/{Uri.EscapeDataString(tournament)}/entries?character_id={Uri.EscapeDataString(character)}", null, stop);

    public Task<BackendConfig> ConfigAsync(string key, CancellationToken stop = default) =>
        AuthorizedAsync<BackendConfig>(HttpMethod.Get, $"v1/configs/{Uri.EscapeDataString(key)}", null, stop);

    private sealed record GuildResponse(BackendGuild? Guild);
}
