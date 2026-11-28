namespace Astra.Network;

public sealed record BackendTournamentSeries(string Id, string Key, string Mode, string Name, DateTimeOffset StartsAt,
    DateTimeOffset? EndsAt, uint DurationSeconds, uint ResetSeconds, uint ResetOffsetSeconds, string ResetCron,
    long RewardGold, BackendItem RewardItem, uint MaxEntrants, uint MaxAttempts, string Scoring, string SortOrder, string ScoreRule);
public sealed record BackendTournamentInstances(BackendTournamentSeries Series, BackendTournament[] Instances, DateTimeOffset? NextBefore);

public sealed partial class BackendClient
{
    public Task<BackendTournamentSeries[]> TournamentSeriesAsync(string after = "", int limit = 50, CancellationToken stop = default) =>
        AuthorizedAsync<BackendTournamentSeries[]>(HttpMethod.Get,
            FormattableString.Invariant($"v1/tournaments/series?after={Uri.EscapeDataString(after)}&limit={limit}"), null, stop);

    public Task<BackendTournamentInstances> TournamentInstancesAsync(string key, DateTimeOffset? before = null, int limit = 50,
        CancellationToken stop = default)
    {
        var cursor = before is DateTimeOffset time ? Uri.EscapeDataString(FormattableString.Invariant($"{time:O}")) : "";
        return AuthorizedAsync<BackendTournamentInstances>(HttpMethod.Get,
            FormattableString.Invariant($"v1/tournaments/series/{Uri.EscapeDataString(key)}/instances?limit={limit}&before={cursor}"), null, stop);
    }
}
