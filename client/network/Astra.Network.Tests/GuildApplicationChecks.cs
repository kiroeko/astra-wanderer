using Astra.Network;

internal static class GuildApplicationChecks
{
    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(12));
        var stop = timeout.Token;
        using var owner = new BackendClient(entry);
        using var applicant = new BackendClient(worker);
        await LoginFreshAsync(owner, "Guild reviewer", stop);
        await LoginFreshAsync(applicant, "Guild applicant", stop);
        var guild = await owner.CreateGuildAsync($"SDK Guild {Guid.NewGuid():N}"[..27], open: false, stop);

        var pending = await applicant.ApplyToGuildAsync(guild.Id, stop);
        if (pending.State != "pending" || pending.GuildId != guild.Id || pending.GuildName != guild.Name)
            throw new InvalidOperationException("Application state or published guild data did not round trip.");
        var mine = await applicant.MyGuildApplicationsAsync(stop: stop);
        var queue = await owner.GuildApplicationsAsync(guild.Id, stop: stop);
        if (mine.Applications.Single() != pending || queue.Applications.Single() != pending)
            throw new InvalidOperationException("The player and cross-host reviewer did not see the same pending application.");

        await applicant.WithdrawGuildApplicationAsync(guild.Id, pending.Id, stop);
        if ((await owner.GuildApplicationsAsync(guild.Id, stop: stop)).Applications.Length != 0)
            throw new InvalidOperationException("Withdrawal did not remove the request from the reviewer queue.");
        var next = await applicant.ApplyToGuildAsync(guild.Id, stop);
        if (next.Id == pending.Id)
            throw new InvalidOperationException("A new application reused the withdrawn application's ID.");

        await owner.DecideGuildApplicationAsync(guild.Id, next.Id, approve: true, stop);
        var joined = await applicant.CurrentGuildAsync(stop);
        if (joined?.Id != guild.Id || joined.Size != 2 ||
            (await applicant.MyGuildApplicationsAsync(stop: stop)).Applications.Length != 0)
            throw new InvalidOperationException("The cross-host decision did not update membership and the applicant queue.");
        Console.WriteLine("C# SDK guild application, withdrawal, review and admission verified across hosts.");
    }

    private static async Task LoginFreshAsync(BackendClient client, string displayName, CancellationToken stop)
    {
        var email = $"guild-sdk-{Guid.NewGuid():N}@example.test";
        var password = Guid.NewGuid().ToString("N");
        await client.RegisterAsync(email, displayName, password, stop);
        await client.LoginAsync(email, password, stop);
    }
}
