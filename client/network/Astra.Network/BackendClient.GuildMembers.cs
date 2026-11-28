namespace Astra.Network;

public enum BackendGuildMemberRole { Owner, Officer, Member }
public enum BackendGuildMemberAction { Kick, Promote, Demote }

public sealed record BackendGuildMemberPage(BackendGuildMember[] Members, string? NextCursor);

public sealed partial class BackendClient
{
    public Task<BackendGuildMemberPage> GuildMembersAsync(string guild, BackendGuildMemberRole? role = null, string after = "",
        int limit = 32, CancellationToken stop = default)
    {
        var filter = role switch
        {
            null => "",
            BackendGuildMemberRole.Owner => "owner",
            BackendGuildMemberRole.Officer => "officer",
            BackendGuildMemberRole.Member => "member",
            _ => throw new ArgumentOutOfRangeException(nameof(role))
        };
        return AuthorizedAsync<BackendGuildMemberPage>(HttpMethod.Get,
            FormattableString.Invariant($"v1/guilds/{Uri.EscapeDataString(guild)}/members?role={filter}&after={Uri.EscapeDataString(after)}&limit={limit}"),
            null, stop);
    }

    public Task ChangeGuildMembersAsync(string guild, BackendGuildMemberAction action, IReadOnlyList<string> accounts,
        CancellationToken stop = default)
    {
        var command = action switch
        {
            BackendGuildMemberAction.Kick => "kick",
            BackendGuildMemberAction.Promote => "promote",
            BackendGuildMemberAction.Demote => "demote",
            _ => throw new ArgumentOutOfRangeException(nameof(action))
        };
        return AuthorizedAsync<object>(HttpMethod.Post,
            $"v1/guilds/{Uri.EscapeDataString(guild)}/members/batch", new { AccountIds = accounts, Action = command }, stop);
    }
}
