namespace Astra.Network;

public sealed record BackendPartyMember(string AccountId, string DisplayName, string CharacterId, bool Ready, bool Online);
public sealed record BackendParty(string Id, string LeaderId, int Capacity, BackendPartyMember[] Members)
{
    public string JoinPolicy { get; init; } = "invite";
    public bool Listed { get; init; }
    public Dictionary<string, string>? Labels { get; init; }
}
public sealed record BackendPartyInvite(string Id, string PartyId, string FromName, DateTimeOffset ExpiresAt);
public sealed record BackendPartySettings(string? JoinPolicy = null, bool? Listed = null, IReadOnlyDictionary<string, string>? Labels = null);
public sealed record BackendPartyListing(string Id, string LeaderId, int Capacity, int MemberCount, string JoinPolicy,
    Dictionary<string, string>? Labels);
public sealed record BackendPartyDirectoryPage(BackendPartyListing[] Parties, string? Next);
public sealed record BackendPartyJoinRequest(string Id, string PartyId, string AccountId, string DisplayName,
    DateTimeOffset CreatedAt, DateTimeOffset ExpiresAt);
public sealed record BackendPartyJoinResult(string State, BackendParty? Party, BackendPartyJoinRequest? Request);
public sealed record BackendMatch(string State, BackendGrant? Grant)
{
    public string? Id { get; init; }
    public string? Mode { get; init; }
    public BackendMatchConfirmation? Confirmation { get; init; }
    public string? Failure { get; init; }
}
public sealed record BackendMatchConfirmation(string Id, DateTimeOffset Deadline, int Players, int Accepted, bool Confirmed);
public sealed record BackendNumericRange(double? Min = null, double? Max = null);
public sealed record BackendMatchOptions(string Region = "", int MinPlayers = 0, int MaxLevelGap = 0)
{
    public IReadOnlyDictionary<string, string>? Labels { get; init; }
    public IReadOnlyDictionary<string, double>? NumericProperties { get; init; }
    public IReadOnlyDictionary<string, BackendNumericRange>? NumericFilters { get; init; }
    public IReadOnlyDictionary<string, string>? StringProperties { get; init; }
    public IReadOnlyDictionary<string, string[]>? StringFilters { get; init; }
}

public sealed record BackendMatchQueue(string Mode, int QueuedGroups, int InFlightGroups, double? OldestQueueSeconds);
public sealed record BackendMatchQueueReport(DateTimeOffset SampledAt, BackendMatchQueue[] Queues);

public sealed partial class BackendClient
{
    public async Task HeartbeatAsync(CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Post, "v1/presence", null, stop);

    public async Task<BackendParty?> PartyAsync(CancellationToken stop = default) =>
        (await AuthorizedAsync<PartyResponse>(HttpMethod.Get, "v1/parties/current", null, stop)).Party;

    public Task<BackendParty> CreatePartyAsync(int capacity, CancellationToken stop = default) =>
        AuthorizedAsync<BackendParty>(HttpMethod.Post, "v1/parties", new { Capacity = capacity }, stop);

    public Task<BackendParty> CreatePartyWithSettingsAsync(int capacity, BackendPartySettings settings, CancellationToken stop = default) =>
        AuthorizedAsync<BackendParty>(HttpMethod.Post, "v1/parties",
            new { Capacity = capacity, settings.JoinPolicy, settings.Listed, settings.Labels }, stop);

    public Task<BackendPartyDirectoryPage> ListPartiesAsync(string? joinPolicy = null,
        IReadOnlyDictionary<string, string>? labels = null, int minSeats = 0, int limit = 50, string? after = null,
        CancellationToken stop = default)
    {
        var query = new List<string> { FormattableString.Invariant($"min_seats={minSeats}"), FormattableString.Invariant($"limit={limit}") };
        if (joinPolicy is not null)
            query.Add($"join_policy={Uri.EscapeDataString(joinPolicy)}");
        if (after is not null)
            query.Add($"after={Uri.EscapeDataString(after)}");
        if (labels is not null)
            foreach (var (key, value) in labels)
                query.Add($"label.{Uri.EscapeDataString(key)}={Uri.EscapeDataString(value)}");
        return AuthorizedAsync<BackendPartyDirectoryPage>(HttpMethod.Get, $"v1/parties?{string.Join('&', query)}", null, stop);
    }

    public Task UpdatePartySettingsAsync(string party, BackendPartySettings settings, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Patch, $"v1/parties/{Uri.EscapeDataString(party)}", settings, stop);

    public Task<BackendPartyJoinResult> JoinPartyAsync(string party, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPartyJoinResult>(HttpMethod.Post, $"v1/parties/{Uri.EscapeDataString(party)}/join", null, stop);

    public Task<BackendPartyJoinRequest[]> PartyJoinRequestsAsync(string party, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPartyJoinRequest[]>(HttpMethod.Get, $"v1/parties/{Uri.EscapeDataString(party)}/join-requests", null, stop);

    public Task ApprovePartyJoinAsync(BackendPartyJoinRequest request, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post,
            $"v1/parties/{Uri.EscapeDataString(request.PartyId)}/join-requests/{Uri.EscapeDataString(request.Id)}/accept", null, stop);

    public Task RemovePartyJoinRequestAsync(BackendPartyJoinRequest request, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete,
            $"v1/parties/{Uri.EscapeDataString(request.PartyId)}/join-requests/{Uri.EscapeDataString(request.Id)}", null, stop);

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
                StringProperties = options?.StringProperties,
                StringFilters = options?.StringFilters,
            }, stop);

    public Task<BackendMatch> CurrentMatchAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendMatch>(HttpMethod.Get, "v1/matchmaking/current", null, stop);

    public Task<BackendMatchQueueReport> MatchQueuesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendMatchQueueReport>(HttpMethod.Get, "v1/matchmaking/queues", null, stop);

    public Task<BackendMatch> DecideMatchConfirmationAsync(string ticket, string confirmation, bool accept, CancellationToken stop = default,
        BackendDungeonSelection? selection = null) =>
        AuthorizedAsync<BackendMatch>(HttpMethod.Post,
            $"v1/matchmaking/tickets/{Uri.EscapeDataString(ticket)}/confirmations/{Uri.EscapeDataString(confirmation)}",
            new { Accept = accept, Selection = selection }, stop);

    public async Task CancelMatchAsync(CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, "v1/matchmaking/current", null, stop);

    public Task CancelMatchTicketAsync(string ticket, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/matchmaking/tickets/{Uri.EscapeDataString(ticket)}", null, stop);

    private sealed record PartyResponse(BackendParty? Party);
}
