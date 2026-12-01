using Astra.Network;

internal static class MatchConfirmationChecks
{
    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(12));
        var stop = timeout.Token;
        using var first = new BackendClient(entry);
        using var second = new BackendClient(worker);
        var a = await RegisterAsync(first, "entry", stop: stop);
        var b = await RegisterAsync(second, "worker", stop: stop);

        var options = new BackendMatchOptions(Region: "match-confirm-smoke", MinPlayers: 2);
        var queued = await first.MatchAsync("arena", "", a.Id, options: options, stop: stop);
        var proposed = await second.MatchAsync("arena", "", b.Id, options: options, stop: stop);
        var firstProposal = await first.CurrentMatchAsync(stop);
        if (queued.State != "queued" || firstProposal.State != "confirming" || proposed.State != "confirming" ||
            firstProposal.Id is null || proposed.Id is null ||
            firstProposal.Confirmation is not { Players: 2, Accepted: 0 } confirmation ||
            proposed.Confirmation?.Id != confirmation.Id || proposed.Grant is not null)
            throw new InvalidOperationException("Two hosts did not propose the same match without preallocating a seat.");

        var accepted = await first.DecideMatchConfirmationAsync(firstProposal.Id, confirmation.Id, true, stop);
        if (accepted.Confirmation is not { Accepted: 1, Confirmed: true } || accepted.Grant is not null)
            throw new InvalidOperationException("A partial vote incorrectly allocated a room.");

        var assigned = await second.DecideMatchConfirmationAsync(proposed.Id, confirmation.Id, true, stop);
        var paired = await first.CurrentMatchAsync(stop);
        if (assigned.State != "matched" || paired.State != "matched" || assigned.Grant is null || paired.Grant is null ||
            assigned.Grant.Room.Id != paired.Grant.Room.Id || assigned.Grant.Ticket == paired.Grant.Ticket)
            throw new InvalidOperationException("Unanimous confirmation did not return distinct grants to the same room.");
        Console.WriteLine("Configured match confirmation and C# SDK verified against two real hosts.");
    }

    private static async Task<BackendCharacter> RegisterAsync(BackendClient backend, string node, CancellationToken stop)
    {
        var username = Guid.NewGuid().ToString("N");
        var password = Guid.NewGuid().ToString("N");
        await backend.RegisterAsync(username, node, password, stop: stop);
        await backend.LoginAsync(username, password, stop);
        return await backend.CreateCharacterAsync(node, "vanguard", stop);
    }
}
