using System.Net;
using Astra.Network;

internal static class GuildRosterChecks
{
    internal static async Task RunAsync(string entry, string worker)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(10));
        var stop = timeout.Token;
        using var owner = new BackendClient(entry);
        using var member = new BackendClient(worker);
        await LogInAsync(owner, "Roster owner", stop);
        await LogInAsync(member, "Roster member", stop);
        var name = $"SDK Roster {Guid.NewGuid():N}"[..28];
        var guild = await owner.CreateGuildAsync(name, open: true, stop);
        await member.JoinGuildAsync(guild.Id, stop);
        var ordinary = await owner.GuildMembersAsync(guild.Id, BackendGuildMemberRole.Member, limit: 1, stop: stop);
        if (ordinary.Members is not [{ Role: "member", DisplayName: "Roster member" } target] || ordinary.NextCursor is not null)
            throw new InvalidDataException("The SDK did not receive the exact filtered guild roster.");

        await owner.ChangeGuildMembersAsync(guild.Id, BackendGuildMemberAction.Promote, [target.AccountId, target.AccountId], stop);
        var officers = await member.GuildMembersAsync(guild.Id, BackendGuildMemberRole.Officer, stop: stop);
        if (officers.Members is not [{ Role: "officer" } officer] || officer.AccountId != target.AccountId)
            throw new InvalidDataException("The second host did not observe the SDK role change.");
        await owner.ChangeGuildMembersAsync(guild.Id, BackendGuildMemberAction.Demote, [target.AccountId], stop);
        if ((await owner.GuildMembersAsync(guild.Id, BackendGuildMemberRole.Officer, stop: stop)).Members.Length != 0)
            throw new InvalidDataException("The SDK still received a demoted officer.");
        await owner.ChangeGuildMembersAsync(guild.Id, BackendGuildMemberAction.Kick, [target.AccountId], stop);
        try
        {
            await member.GuildMembersAsync(guild.Id, stop: stop);
            throw new InvalidDataException("The kicked login could still read the guild roster.");
        }
        catch (BackendException error) when (error.Status == HttpStatusCode.Forbidden)
        {
        }
        Console.WriteLine("GUILD_MEMBERS_OK");
    }

    private static async Task LogInAsync(BackendClient client, string name, CancellationToken stop)
    {
        var email = $"guild-members-{Guid.NewGuid():N}@example.test";
        var password = Guid.NewGuid().ToString("N");
        await client.RegisterAsync(email, name, password, stop);
        await client.LoginAsync(email, password, stop);
    }
}
