using System.Runtime.CompilerServices;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendGuildMember(string AccountId, string DisplayName, string Role);
public sealed record BackendGuild(string Id, string Name, string OwnerId, bool Open, int Size,
    string Description, string Language, string AvatarUrl, int MaxMembers, string Revision, BackendGuildMember[]? Members);
public sealed record BackendGuildDirectoryPage(BackendGuild[] Guilds, string? NextCursor);
public sealed record BackendGuildProfilePatch(string Revision, string? Name = null, bool? Open = null,
    string? Description = null, string? Language = null, string? AvatarUrl = null);
public sealed record BackendGuildApplication(string Id, string GuildId, string? GuildName, string AccountId, string? DisplayName,
    string State, DateTimeOffset CreatedAt, DateTimeOffset? DecidedAt);
public sealed record BackendGuildApplicationPage(BackendGuildApplication[] Applications, string? NextCursor);
public sealed record BackendGuildBan(string AccountId, string? DisplayName, DateTimeOffset BannedAt, DateTimeOffset? ExpiresAt);
public sealed record BackendGuildBanPage(BackendGuildBan[] Bans, string? NextCursor);
public sealed record BackendTournament(string Id, string Mode, string Name, DateTimeOffset StartsAt, DateTimeOffset EndsAt,
    long RewardGold, BackendItem RewardItem, string? Winner, DateTimeOffset? SettledAt, string? SeriesId,
    uint MaxEntrants, uint MaxAttempts, ulong EntrantCount, string Scoring, string SortOrder, string ScoreRule,
    DateTimeOffset? CanceledAt = null);
public sealed record BackendTournamentRank(string CharacterId, string Name, ulong Wins, ulong Rank,
    ulong AttemptsUsed, ulong MaxAttempts, uint ExtraAttempts, long? Score, long? SecondaryScore);
public sealed record BackendTournamentRankPage(BackendTournamentRank[] Ranks, string? PrevCursor, string? NextCursor);
public sealed record BackendTournamentDirectory(BackendTournament[] Tournaments, string? NextCursor);
public sealed record BackendTournamentEntry(string CharacterId, DateTimeOffset JoinedAt, ulong Wins,
    ulong AttemptsUsed, ulong MaxAttempts, uint ExtraAttempts, bool Disqualified, long? Score, long? SecondaryScore);
public sealed record BackendConfig(string Id, string Key, DateTimeOffset EffectiveAt, int RolloutPercent, uint FormatVersion, JsonElement Value, bool Default = false);
public sealed record BackendConfigPage(BackendConfig[] Items, string? Next);
public sealed record BackendConfigUpdate(string Key, BackendConfig? Release, bool Snapshot);

public sealed partial class BackendClient
{
    public Task<BackendGuildDirectoryPage> GuildDirectoryAsync(string search = "", string language = "", bool? open = null,
        int? minSize = null, int? maxSize = null, string after = "", int limit = 32, CancellationToken stop = default)
    {
        var query = FormattableString.Invariant(
            $"v1/guilds?search={Uri.EscapeDataString(search)}&language={Uri.EscapeDataString(language)}&after={Uri.EscapeDataString(after)}&limit={limit}");
        if (open is { } accepting)
            query += accepting ? "&open=true" : "&open=false";
        if (minSize is { } minimum)
            query += FormattableString.Invariant($"&min_size={minimum}");
        if (maxSize is { } maximum)
            query += FormattableString.Invariant($"&max_size={maximum}");
        return AuthorizedAsync<BackendGuildDirectoryPage>(HttpMethod.Get, query, null, stop);
    }

    public async Task<BackendGuild?> CurrentGuildAsync(CancellationToken stop = default) =>
        (await AuthorizedAsync<GuildResponse>(HttpMethod.Get, "v1/guilds/current", null, stop)).Guild;

    public Task<BackendGuild> CreateGuildAsync(string name, bool open, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuild>(HttpMethod.Post, "v1/guilds", new { Name = name, Open = open }, stop);

    public Task<BackendGuild> UpdateGuildProfileAsync(string guild, BackendGuildProfilePatch patch, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuild>(HttpMethod.Patch, $"v1/guilds/{Uri.EscapeDataString(guild)}", patch, stop);

    public Task<BackendGuild> JoinGuildAsync(string guild, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuild>(HttpMethod.Post, $"v1/guilds/{Uri.EscapeDataString(guild)}/join", null, stop);

    public Task<BackendGuildApplication> ApplyToGuildAsync(string guild, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuildApplication>(HttpMethod.Post, GuildApplicationsPath(guild), null, stop);

    public Task<BackendGuildApplicationPage> MyGuildApplicationsAsync(string after = "", int limit = 20,
        CancellationToken stop = default) =>
        ReadGuildApplicationsAsync("v1/guilds/applications", after, limit, stop);

    public Task<BackendGuildApplicationPage> GuildApplicationsAsync(string guild, string after = "", int limit = 20,
        CancellationToken stop = default) =>
        ReadGuildApplicationsAsync(GuildApplicationsPath(guild), after, limit, stop);

    public Task WithdrawGuildApplicationAsync(string guild, string application, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"{GuildApplicationsPath(guild)}/{Uri.EscapeDataString(application)}", null, stop);

    public Task DecideGuildApplicationAsync(string guild, string application, bool approve, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Patch, $"{GuildApplicationsPath(guild)}/{Uri.EscapeDataString(application)}",
            new { Decision = approve ? "approve" : "reject" }, stop);

    public Task DecideGuildApplicationsAsync(string guild, IReadOnlyList<string> applicationIds, bool approve,
        CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Patch, GuildApplicationsPath(guild),
            new { ApplicationIds = applicationIds, Decision = approve ? "approve" : "reject" }, stop);

    public Task<BackendGuildBanPage> GuildBansAsync(string guild, string after = "", int limit = 20,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendGuildBanPage>(HttpMethod.Get,
            FormattableString.Invariant($"{GuildBansPath(guild)}?after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    public Task BanGuildAccountsAsync(string guild, IReadOnlyList<string> accountIds, int durationSeconds = 0,
        CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, GuildBansPath(guild), new { AccountIds = accountIds, DurationSeconds = durationSeconds }, stop);

    public Task UnbanGuildAccountAsync(string guild, string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"{GuildBansPath(guild)}/{Uri.EscapeDataString(account)}", null, stop);

    private Task<BackendGuildApplicationPage> ReadGuildApplicationsAsync(string path, string after, int limit, CancellationToken stop) =>
        AuthorizedAsync<BackendGuildApplicationPage>(HttpMethod.Get,
            FormattableString.Invariant($"{path}?after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    private static string GuildApplicationsPath(string guild) =>
        $"v1/guilds/{Uri.EscapeDataString(guild)}/applications";

    private static string GuildBansPath(string guild) => $"v1/guilds/{Uri.EscapeDataString(guild)}/bans";

    public async Task InviteToGuildAsync(string guild, string account, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Post, $"v1/guilds/{Uri.EscapeDataString(guild)}/invites", new { AccountId = account }, stop);

    public async Task LeaveGuildAsync(string guild, CancellationToken stop = default)
    {
        var account = Session?.Id ?? "";
        await AuthorizedAsync<object>(HttpMethod.Delete, $"v1/guilds/{Uri.EscapeDataString(guild)}/members/{Uri.EscapeDataString(account)}", null, stop);
    }

    public Task<BackendTournamentDirectory> TournamentsAsync(string after = "", int limit = 32, string mode = "",
        DateTimeOffset? startsBefore = null, DateTimeOffset? endsAfter = null, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentDirectory>(HttpMethod.Get, FormattableString.Invariant(
            $"v1/tournaments?after={Uri.EscapeDataString(after)}&limit={limit}&mode={Uri.EscapeDataString(mode)}&starts_before={TournamentDateParameter(startsBefore)}&ends_after={TournamentDateParameter(endsAfter)}"), null, stop);

    private static string TournamentDateParameter(DateTimeOffset? value) => value is null ? "" :
        Uri.EscapeDataString(FormattableString.Invariant($"{value.Value.UtcDateTime:yyyy-MM-ddTHH:mm:ss.ffffffZ}"));

    public async Task EnterTournamentAsync(string tournament, string character, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Post, $"v1/tournaments/{Uri.EscapeDataString(tournament)}/entries",
            new { CharacterId = character }, stop);

    public Task<BackendTournamentRankPage> TournamentBoardAsync(string tournament, string cursor = "", int limit = 100,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentRankPage>(HttpMethod.Get, FormattableString.Invariant(
            $"v1/tournaments/{Uri.EscapeDataString(tournament)}/leaderboard?limit={limit}&cursor={Uri.EscapeDataString(cursor)}"), null, stop);

    public Task<BackendTournamentRankPage> LookupTournamentRanksAsync(string tournament, IReadOnlyList<string> characters,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentRankPage>(HttpMethod.Post,
            $"v1/tournaments/{Uri.EscapeDataString(tournament)}/leaderboard/lookup", new { CharacterIds = characters }, stop);

    public Task<BackendTournamentRankPage> TournamentBoardAroundAsync(string tournament, string character,
        int limit = 11, string cursor = "", CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentRankPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/tournaments/{Uri.EscapeDataString(tournament)}/leaderboard/around/{Uri.EscapeDataString(character)}?limit={limit}&cursor={Uri.EscapeDataString(cursor)}"),
            null, stop);

    public Task<BackendTournamentEntry> TournamentEntryAsync(string tournament, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentEntry>(HttpMethod.Get,
            $"v1/tournaments/{Uri.EscapeDataString(tournament)}/entries?character_id={Uri.EscapeDataString(character)}", null, stop);

    public Task<BackendConfig> ConfigAsync(string key, CancellationToken stop = default) =>
        AuthorizedAsync<BackendConfig>(HttpMethod.Get, $"v1/configs/{Uri.EscapeDataString(key)}", null, stop);

    public Task<BackendConfigPage> ConfigsAsync(string after = "", int limit = 32, CancellationToken stop = default) =>
        AuthorizedAsync<BackendConfigPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/configs?after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    /// <summary>Read each requested key's current value, then receive changes for this account. Reopen to resync.</summary>
    public async IAsyncEnumerable<BackendConfigUpdate> ConfigsLiveAsync(IReadOnlyList<string> keys,
        [EnumeratorCancellation] CancellationToken stop = default)
    {
        var query = string.Join("&", keys.Select(key => $"key={Uri.EscapeDataString(key)}"));
        using var response = await OpenEventStreamAsync($"v1/live/configs?{query}", stop);
        using var reader = new StreamReader(await response.Content.ReadAsStreamAsync(stop));
        string? kind = null, data = null;
        while (await reader.ReadLineAsync(stop) is { } line)
        {
            if (line.StartsWith("event: ", StringComparison.Ordinal))
                kind = line[7..];
            else if (line.StartsWith("data: ", StringComparison.Ordinal))
                data = line[6..];
            else if (line.Length == 0)
            {
                if (kind == "config" && data is not null)
                    yield return JsonSerializer.Deserialize<BackendConfigUpdate>(data, JsonOptions)
                        ?? throw new InvalidDataException("Missing the configuration update.");
                kind = data = null;
            }
        }
    }

    private sealed record GuildResponse(BackendGuild? Guild);
}
