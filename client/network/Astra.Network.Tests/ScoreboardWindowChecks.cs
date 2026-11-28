using Astra.Network;

internal static class ScoreboardWindowChecks
{
    public static async Task RunAsync(string entrance, string worker, string email, string password,
        string key, string leader, string runnerUp)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(10));
        var stop = timeout.Token;
        using var first = new BackendClient(entrance);
        using var second = new BackendClient(worker);
        await first.LoginAsync(email, password, stop);
        await second.LoginAsync(email, password, stop);

        var history = await first.ScoreboardWindowsAsync(key, limit: 1, stop: stop);
        if (history.Board.ResetSeconds != 10 || history.Board.ResetOffsetSeconds != 3 || history.Board.MaxSubmissions != 2 ||
            history.Current.Id != 4 || history.Current.Closed || history.Closed is not [{ Id: 3, Closed: true }] || history.NextBefore != 3)
            throw new InvalidOperationException("The window directory lost boundaries or the closed-window cursor.");
        var older = await second.ScoreboardWindowsAsync(key, history.NextBefore.Value, stop: stop);
        if (older.Closed is not [{ Id: 2, Closed: true }, { Id: 1, Closed: true }] || older.NextBefore is not null)
            throw new InvalidOperationException("Switching hosts changed the older-window sequence.");

        var top = await first.ScoreboardWindowAsync(key, 1, limit: 1, stop: stop);
        if (top.Window is not { Id: 1, Closed: true } || top.Entries is not [{ Rank: 1, Score: 100, Submissions: 2 }] ||
            top.Entries[0].CharacterId != leader || string.IsNullOrEmpty(top.NextCursor))
            throw new InvalidOperationException("Closed top scores or submission counts changed.");
        var olderScore = await second.ScoreboardAsync(key, top.NextCursor, limit: 1, stop: stop);
        if (olderScore.Window.Id != 1 || olderScore.Entries is not [{ Rank: 2, Score: 75 }] ||
            olderScore.Entries[0].CharacterId != runnerUp)
            throw new InvalidOperationException("The cursor paged the wrong window on the second host.");
        var around = await second.ScoreboardAroundInWindowAsync(key, runnerUp, 1, limit: 2, stop: stop);
        if (around.Entries is not [{ Rank: 1 }, { Rank: 2 }] || around.Window.Id != 1)
            throw new InvalidOperationException("The closed-window around query returned current scores.");
        var current = await first.ScoreboardAsync(key, stop: stop);
        if (current.Window.Id != 4 || current.Entries.Length != 0)
            throw new InvalidOperationException("Previous-window scores leaked into the current board.");
    }
}
