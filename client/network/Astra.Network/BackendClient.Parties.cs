namespace Astra.Network;

public sealed record BackendPartyMember(string AccountId, string DisplayName, string CharacterId, bool Ready, bool Online);
public sealed record BackendParty(string Id, string LeaderId, int Capacity, BackendPartyMember[] Members);
public sealed record BackendPartyInvite(string Id, string PartyId, string FromName, DateTimeOffset ExpiresAt);
public sealed record BackendMatch(string State, BackendGrant? Grant)
{
    public string? Id { get; init; }
}
public sealed record BackendNumericRange(double? Min = null, double? Max = null);
public sealed record BackendMatchOptions(string Region = "", int MinPlayers = 0, int MaxLevelGap = 0)
{
    public IReadOnlyDictionary<string, string>? Labels { get; init; }
    public IReadOnlyDictionary<string, double>? NumericProperties { get; init; }
    public IReadOnlyDictionary<string, BackendNumericRange>? NumericFilters { get; init; }
}

public sealed partial class BackendClient
{
    public async Task HeartbeatAsync(CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Post, "v1/presence", null, stop);

    public async Task<BackendParty?> PartyAsync(CancellationToken stop = default) =>
        (await AuthorizedAsync<PartyResponse>(HttpMethod.Get, "v1/parties/current", null, stop)).Party;

    public Task<BackendParty> CreatePartyAsync(int capacity, CancellationToken stop = default) =>
        AuthorizedAsync<BackendParty>(HttpMethod.Post, "v1/parties", new { Capacity = capacity }, stop);

    public Task<BackendPartyInvite[]> PartyInvitesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPartyInvite[]>(HttpMethod.Get, "v1/party-invites", null, stop);

    public Task<BackendPartyInvite> InviteAsync(string party, string account, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPartyInvite>(HttpMethod.Post, $"v1/parties/{Uri.EscapeDataString(party)}/invites",
            new { AccountId = account }, stop);

    public Task<BackendParty> AcceptInviteAsync(BackendPartyInvite invite, CancellationToken stop = default) =>
        AuthorizedAsync<BackendParty>(HttpMethod.Post,
            $"v1/parties/{Uri.EscapeDataString(invite.PartyId)}/invites/{Uri.EscapeDataString(invite.Id)}/accept", null, stop);

    public async Task DeclineInviteAsync(BackendPartyInvite invite, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, $"v1/party-invites/{Uri.EscapeDataString(invite.Id)}", null, stop);

    public async Task ReadyAsync(string party, string character, bool ready, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Patch, $"v1/parties/{Uri.EscapeDataString(party)}/members/me",
            new { CharacterId = character, Ready = ready }, stop);

    public async Task LeavePartyAsync(string party, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, $"v1/parties/{Uri.EscapeDataString(party)}/members/me", null, stop);

    public Task TransferPartyLeadershipAsync(string party, string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Patch, $"v1/parties/{Uri.EscapeDataString(party)}/leader", new { AccountId = account }, stop);

    public Task RemovePartyMemberAsync(string party, string account, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/parties/{Uri.EscapeDataString(party)}/members/{Uri.EscapeDataString(account)}", null, stop);

    public Task ClosePartyAsync(string party, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/parties/{Uri.EscapeDataString(party)}", null, stop);

    public Task<BackendMatch> MatchAsync(string mode, string party, string character, string room = "", CancellationToken stop = default,
        BackendMatchOptions? options = null) =>
        AuthorizedAsync<BackendMatch>(HttpMethod.Post, "v1/matchmaking",
            new
            {
                Mode = mode,
                PartyId = party,
                CharacterId = character,
                RoomId = room,
                Region = options?.Region ?? "",
                MinPlayers = options?.MinPlayers ?? 0,
                MaxLevelGap = options?.MaxLevelGap ?? 0,
                Labels = options?.Labels,
                NumericProperties = options?.NumericProperties,
                NumericFilters = options?.NumericFilters,
            }, stop);

    public Task<BackendMatch> CurrentMatchAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendMatch>(HttpMethod.Get, "v1/matchmaking/current", null, stop);

    public async Task CancelMatchAsync(CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, "v1/matchmaking/current", null, stop);

    public Task CancelMatchTicketAsync(string ticket, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/matchmaking/tickets/{Uri.EscapeDataString(ticket)}", null, stop);

    private sealed record PartyResponse(BackendParty? Party);
}
