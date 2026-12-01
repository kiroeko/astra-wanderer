using Astra.Network;

internal static class TournamentSeriesChecks
{
    public static async Task RunAsync(string host, string username, string password, string key, string first, string second)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(10));
        var stop = timeout.Token;
        using var client = new BackendClient(host);
        await client.LoginAsync(username, password, stop);

        var series = (await client.TournamentSeriesAsync(stop: stop)).Single(item => item.Key == key);
        if (series is not { DurationSeconds: 12, ResetSeconds: 30, ResetOffsetSeconds: 5, EndsAt: not null })
            throw new InvalidOperationException("The SDK lost the recurring tournament schedule.");
        var recent = await client.TournamentInstancesAsync(key, limit: 1, stop: stop);
        if (recent.Series.Id != series.Id || recent.Instances is not [{ Winner: null, SeriesId: not null }] ||
            recent.Instances[0].SeriesId != series.Id || recent.NextBefore is not { } before)
            throw new InvalidOperationException("The standing upcoming instance failed to round-trip.");
        var history = await client.TournamentInstancesAsync(key, before, 2, stop);
        if (history.Instances is not [{ SettledAt: not null }, { SettledAt: not null }] ||
            history.Instances[0].Id != second || history.Instances[1].Id != first || history.NextBefore is not null)
            throw new InvalidOperationException("Tournament history did not follow the instance cursor.");
        var firstRank = (await client.TournamentBoardAsync(first, stop: stop)).Ranks;
        var secondRank = (await client.TournamentBoardAsync(second, stop: stop)).Ranks;
        if (firstRank.Length != 1 || secondRank.Length != 1 || firstRank[0].CharacterId == secondRank[0].CharacterId)
            throw new InvalidOperationException("The SDK did not recover separate tournament rankings.");
        var selected = await client.LookupTournamentRanksAsync(first, [secondRank[0].CharacterId, firstRank[0].CharacterId], stop);
        if (!selected.Ranks.SequenceEqual(firstRank))
            throw new InvalidOperationException("The SDK's batch results included another tournament's rank.");
        var directory = await client.TournamentsAsync(limit: 1, mode: series.Mode, startsBefore: history.Instances[0].EndsAt,
            endsAfter: history.Instances[1].StartsAt, stop: stop);
        if (directory.Tournaments is not [{ }] || directory.Tournaments[0].Id != second || directory.NextCursor is not { } cursor)
            throw new InvalidOperationException("The filtered tournament directory lost its first page or continuation.");
        var prior = await client.TournamentsAsync(cursor, limit: 1, mode: series.Mode, startsBefore: history.Instances[0].EndsAt,
            endsAfter: history.Instances[1].StartsAt, stop: stop);
        if (prior.Tournaments is not [{ }] || prior.Tournaments[0].Id != first || prior.NextCursor is not null)
            throw new InvalidOperationException("The SDK could not continue to the older tournament instance.");
        var around = await client.TournamentBoardAroundAsync(first, firstRank[0].CharacterId, limit: 3, stop: stop);
        var otherInstance = await client.TournamentBoardAroundAsync(second, firstRank[0].CharacterId, stop: stop);
        if (!around.Ranks.SequenceEqual(firstRank) || around.PrevCursor is not null || around.NextCursor is not null ||
            otherInstance.Ranks.Length != 0)
            throw new InvalidOperationException("The SDK's around-character ranking crossed tournament instances or returned an invalid cursor.");
        var allowance = await client.TournamentEntryAsync(first, firstRank[0].CharacterId, stop);
        if (allowance is not { Wins: 1, AttemptsUsed: 1, MaxAttempts: 0, ExtraAttempts: 0, Disqualified: false } || firstRank[0].AttemptsUsed != 1 ||
            history.Instances[1].EntrantCount != 1)
            throw new InvalidOperationException("Unlimited tournament attempt counts failed to round-trip.");
    }
}
