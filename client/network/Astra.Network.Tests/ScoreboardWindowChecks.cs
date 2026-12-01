using Astra.Network;

internal static class ScoreboardWindowChecks
{
    public static async Task RunAsync(string entrance, string worker, string username, string password,
        string key, string leader, string runnerUp)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(10));
        var stop = timeout.Token;
        using var first = new BackendClient(entrance);
        using var second = new BackendClient(worker);
        await first.LoginAsync(username, password, stop);
        await second.LoginAsync(username, password, stop);

        var history = await first.ScoreboardWindowsAsync(key, limit: 1, stop: stop);
        if (history.Board.ResetSeconds != 10 || history.Board.ResetOffsetSeconds != 3 || history.Board.MaxSubmissions != 2 ||
            history.Current.Id != 4 || history.Current.Closed || history.Closed is not [{ Id: 3, Closed: true }] || history.NextBefore != 3)
            throw new InvalidOperationException("The window directory lost boundaries or the closed-window cursor.");
        var older = await second.ScoreboardWindowsAsync(key, history.NextBefore.Value, stop: stop);
        if (older.Closed is not [{ Id: 2, Closed: true }, { Id: 1, Closed: true }] || older.NextBefore is not null)
            throw new InvalidOperationException("Switching hosts changed the older-window sequence.");

        var top = await first.ScoreboardWindowAsync(key, 1, limit: 1, stop: stop);
        if (top.Window is not { Id: 1, Closed: true } || top.Entries is not [{ Rank: 1, Score: 100, Submissions: 2 }] ||
            top.Entries[0].ParticipantId != leader || string.IsNullOrEmpty(top.NextCursor))
            throw new InvalidOperationException("Closed top scores or submission counts changed.");
        var olderScore = await second.ScoreboardAsync(key, top.NextCursor, limit: 1, stop: stop);
        if (olderScore.Window.Id != 1 || olderScore.Entries is not [{ Rank: 2, Score: 75 }] ||
            olderScore.Entries[0].ParticipantId != runnerUp)
            throw new InvalidOperationException("The cursor paged the wrong window on the second host.");
        var fromRank = await first.ScoreboardFromRankAsync(key, 2, window: 1, limit: 1, stop: stop);
        var firstByRank = await second.ScoreboardFromRankAsync(key, 1, window: 1, limit: 1, stop: stop);
        if (fromRank.Window.Id != 1 || !fromRank.Entries.SequenceEqual(olderScore.Entries) ||
            firstByRank.NextCursor != top.NextCursor || !firstByRank.Entries.SequenceEqual(top.Entries))
            throw new InvalidOperationException("Absolute-rank seek did not match the historical keyset.");
        var continued = await first.ScoreboardAsync(key, firstByRank.NextCursor!, limit: 1, stop: stop);
        if (continued.Window.Id != 1 || !continued.Entries.SequenceEqual(fromRank.Entries))
            throw new InvalidOperationException("Rank-seek continuation crossed to the current window on another host.");
        var around = await second.ScoreboardAroundInWindowAsync(key, runnerUp, 1, limit: 2, stop: stop);
        if (around.Entries is not [{ Rank: 1 }, { Rank: 2 }] || around.Window.Id != 1)
            throw new InvalidOperationException("The closed-window around query returned current scores.");
        var selected = await second.LookupScoreboardAsync(key, [runnerUp, leader, runnerUp], 1, stop);
        if (!selected.Entries.SequenceEqual(around.Entries) || selected.Window.Id != 1 || selected.NextCursor is not null)
            throw new InvalidOperationException("The generic score lookup changed the ordering or window.");
        var current = await first.ScoreboardAsync(key, stop: stop);
        var currentFromRank = await second.ScoreboardFromRankAsync(key, 1, stop: stop);
        if (current.Window.Id != 4 || current.Entries.Length != 0 ||
            currentFromRank.Window.Id != 4 || currentFromRank.Entries.Length != 0)
            throw new InvalidOperationException("Previous-window scores leaked into the current board.");
    }

    public static async Task RunCalendarAsync(string host, string username, string password, string key)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(10));
        var stop = timeout.Token;
        using var client = new BackendClient(host);
        await client.LoginAsync(username, password, stop);

        var history = await client.ScoreboardWindowsAsync(key, limit: 1, stop: stop);
        var january = new DateTimeOffset(2025, 1, 1, 7, 15, 0, TimeSpan.Zero);
        if (history.Board.ResetCron != "15 7 1 * *" || history.Board.ResetSeconds != 0 || history.Current.StartsAt != january ||
            history.Closed is not [{ Closed: true }] || history.Closed[0].EndsAt != january || history.NextBefore != history.Closed[0].Id)
            throw new InvalidOperationException("Calendar schedule or year boundary is incorrect.");
        var winter = await client.ScoreboardWindowAsync(key, history.Closed[0].Id, stop: stop);
        if (!winter.Window.Closed || winter.Window.StartsAt != january.AddMonths(-1) || winter.Entries.Length != 0)
            throw new InvalidOperationException("The SDK could not navigate to the previous calendar window.");
        var initial = await client.ScoreboardWindowAsync(key, 1, stop: stop);
        if (!initial.Window.Closed || initial.Entries is not [{ Score: 100, Submissions: 1 }])
            throw new InvalidOperationException("The SDK did not recover the first calendar window's historic score.");
    }
}
