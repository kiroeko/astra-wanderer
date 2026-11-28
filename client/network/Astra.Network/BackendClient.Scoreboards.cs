namespace Astra.Network;

public sealed record BackendScoreboard(string Id, string Key, string Name, string Order, string Rule);
public sealed record BackendScoreboardEntry(string CharacterId, string Name, long Score, long SecondaryScore, ulong Rank);
public sealed record BackendScoreboardPage(BackendScoreboard Board, BackendScoreboardEntry[] Entries, string? NextCursor);
public sealed record BackendScoreboardDirectory(BackendScoreboard[] Boards, string? NextKey);

public sealed partial class BackendClient
{
    public Task<BackendScoreboardDirectory> ScoreboardsAsync(string after = "", int limit = 32, CancellationToken stop = default) =>
        AuthorizedAsync<BackendScoreboardDirectory>(HttpMethod.Get,
            FormattableString.Invariant($"v1/scoreboards?after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    public Task<BackendScoreboardPage> ScoreboardAsync(string key, string after = "", int limit = 20, CancellationToken stop = default) =>
        AuthorizedAsync<BackendScoreboardPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/scoreboards/{Uri.EscapeDataString(key)}?after={Uri.EscapeDataString(after)}&limit={limit}"),
            null, stop);

    public Task<BackendScoreboardPage> ScoreboardAroundAsync(string key, string character, int limit = 11,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendScoreboardPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/scoreboards/{Uri.EscapeDataString(key)}/around/{Uri.EscapeDataString(character)}?limit={limit}"),
            null, stop);
}
