namespace Astra.Network;

public sealed record BackendScoreboard(string Id, string Key, string Name, string Order, string Rule,
    uint ResetSeconds, uint ResetOffsetSeconds, string ResetCron, uint MaxSubmissions, DateTimeOffset CreatedAt);
public sealed record BackendScoreboardWindow(ulong Id, DateTimeOffset StartsAt, DateTimeOffset? EndsAt, bool Closed);
public sealed record BackendScoreboardEntry(string ParticipantId, string Name, long Score, long SecondaryScore, ulong Rank, uint Submissions);
public sealed record BackendScoreboardPage(BackendScoreboard Board, BackendScoreboardWindow Window,
    BackendScoreboardEntry[] Entries, string? NextCursor);
public sealed record BackendScoreboardDirectory(BackendScoreboard[] Boards, string? NextKey);
public sealed record BackendScoreboardWindowsPage(BackendScoreboard Board, BackendScoreboardWindow Current,
    BackendScoreboardWindow[] Closed, ulong? NextBefore);

public sealed partial class BackendClient
{
    public Task<BackendScoreboardDirectory> ScoreboardsAsync(string after = "", int limit = 32, CancellationToken stop = default) =>
        AuthorizedAsync<BackendScoreboardDirectory>(HttpMethod.Get,
            FormattableString.Invariant($"v1/scoreboards?after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    public Task<BackendScoreboardPage> ScoreboardAsync(string key, string after = "", int limit = 20, CancellationToken stop = default) =>
        ScoreboardEntriesAsync(key, after, limit, "", stop);

    public Task<BackendScoreboardPage> ScoreboardWindowAsync(string key, ulong window, string after = "", int limit = 20,
        CancellationToken stop = default) =>
        ScoreboardEntriesAsync(key, after, limit, WindowParameter(window), stop);

    /// <summary>Read a page beginning at an absolute rank from 1 through 10,000, inclusive.</summary>
    /// <remarks>Omit the window for the active board. Use the returned cursor for subsequent pages.</remarks>
    public Task<BackendScoreboardPage> ScoreboardFromRankAsync(string key, long rank, ulong? window = null, int limit = 20,
        CancellationToken stop = default) =>
        ScoreboardEntriesAsync(key, "", limit,
            FormattableString.Invariant($"&from_rank={rank}") + (window is { } id ? WindowParameter(id) : ""), stop);

    public Task<BackendScoreboardPage> LookupScoreboardAsync(string key, IReadOnlyList<string> participants,
        ulong? window = null, CancellationToken stop = default) =>
        AuthorizedAsync<BackendScoreboardPage>(HttpMethod.Post,
            $"v1/scoreboards/{Uri.EscapeDataString(key)}/lookup{(window is { } id ? FormattableString.Invariant($"?window={id}") : "")}",
            new { ParticipantIds = participants }, stop);

    public Task<BackendScoreboardPage> ScoreboardAroundAsync(string key, string participant, int limit = 11,
        CancellationToken stop = default) =>
        ScoreboardAroundEntriesAsync(key, participant, limit, "", stop);

    public Task<BackendScoreboardPage> ScoreboardAroundInWindowAsync(string key, string participant, ulong window, int limit = 11,
        CancellationToken stop = default) =>
        ScoreboardAroundEntriesAsync(key, participant, limit, WindowParameter(window), stop);

    public Task<BackendScoreboardWindowsPage> ScoreboardWindowsAsync(string key, ulong before = 0, int limit = 20,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendScoreboardWindowsPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/scoreboards/{Uri.EscapeDataString(key)}/windows?before={before}&limit={limit}"), null, stop);

    private static string WindowParameter(ulong window) => FormattableString.Invariant($"&window={window}");

    private Task<BackendScoreboardPage> ScoreboardEntriesAsync(string key, string after, int limit, string window, CancellationToken stop) =>
        AuthorizedAsync<BackendScoreboardPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/scoreboards/{Uri.EscapeDataString(key)}?after={Uri.EscapeDataString(after)}&limit={limit}{window}"),
            null, stop);

    private Task<BackendScoreboardPage> ScoreboardAroundEntriesAsync(string key, string participant, int limit, string window, CancellationToken stop) =>
        AuthorizedAsync<BackendScoreboardPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/scoreboards/{Uri.EscapeDataString(key)}/around/{Uri.EscapeDataString(participant)}?limit={limit}{window}"),
            null, stop);
}
