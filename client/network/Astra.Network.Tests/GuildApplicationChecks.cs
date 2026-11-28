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
        guild = await owner.UpdateGuildProfileAsync(guild.Id,
            new(guild.Revision, Description: "Discoverable guild", Language: "zh-CN"), stop);
        var directory = await applicant.GuildDirectoryAsync(guild.Name, "zh-cn", open: false, minSize: 1, maxSize: 1, stop: stop);
        if (directory.Guilds is not [var listed] || listed.Id != guild.Id || listed.Revision != guild.Revision ||
            listed.Description != "Discoverable guild" || directory.NextCursor is not null)
            throw new InvalidOperationException("The edited guild could not be found from another host with its directory filters.");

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

        await owner.DecideGuildApplicationsAsync(guild.Id, [next.Id], approve: true, stop);
        var joined = await applicant.CurrentGuildAsync(stop);
        if (joined?.Id != guild.Id || joined.Size != 2 ||
            (await applicant.MyGuildApplicationsAsync(stop: stop)).Applications.Length != 0)
            throw new InvalidOperationException("The cross-host decision did not update membership and the applicant queue.");
        await owner.BanGuildAccountsAsync(guild.Id, [next.AccountId], durationSeconds: 60, stop);
        var banned = (await owner.GuildBansAsync(guild.Id, stop: stop)).Bans.Single();
        if (banned.AccountId != next.AccountId || banned.ExpiresAt is null || await applicant.CurrentGuildAsync(stop) is not null)
            throw new InvalidOperationException("The timed guild ban did not round-trip or revoke membership.");
        await owner.UnbanGuildAccountAsync(guild.Id, next.AccountId, stop);
        if ((await owner.GuildBansAsync(guild.Id, stop: stop)).Bans.Length != 0)
            throw new InvalidOperationException("Unban did not remove the applicant from the active moderation list.");
        Console.WriteLine("C# SDK guild discovery, profile, application, withdrawal, batch review, admission and moderation verified across hosts.");
    }

    private static async Task LoginFreshAsync(BackendClient client, string displayName, CancellationToken stop)
    {
        var email = $"guild-sdk-{Guid.NewGuid():N}@example.test";
        var password = Guid.NewGuid().ToString("N");
        await client.RegisterAsync(email, displayName, password, stop);
        await client.LoginAsync(email, password, stop);
    }
}
