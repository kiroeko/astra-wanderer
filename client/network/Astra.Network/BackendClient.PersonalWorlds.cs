namespace Astra.Network;

public sealed record BackendPersonalWorld(string WorldId, string OwnerId, string Mode, bool CanEdit,
    string VisitPolicy, bool VisitsOpen, bool Temporary, string? Name = null);
public sealed record BackendWorldVisitRequest(string WorldId, string OwnerId, string OwnerName, string ApplicantId,
    string Applicant, DateTimeOffset RequestedAt, bool VisitsOpen, string? MapKey = null, DateTimeOffset? ExpiresAt = null);
public sealed record BackendPersonalMap(string Key, string Name, string WorldMode);
public sealed record BackendMapVisitPolicy(string WorldId, string MapKey, string Policy);

public sealed partial class BackendClient
{
    public Task<BackendGrant> CurrentWorldVisitAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Get, "v1/player-save/world-visits/current", null, stop);

    public Task<BackendGrant> ReturnFromWorldVisitAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, "v1/player-save/world-visits/current/return", new { }, stop);

    public Task<BackendPersonalWorld[]> PersonalWorldsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPersonalWorld[]>(HttpMethod.Get, "v1/personal-worlds", null, stop);

    public Task<BackendPersonalMap[]> PersonalMapsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPersonalMap[]>(HttpMethod.Get, "v1/personal-worlds/maps", null, stop);

    public Task<BackendWorldVisitRequest[]> WorldVisitRequestsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendWorldVisitRequest[]>(HttpMethod.Get, "v1/player-save/world-visits", null, stop);

    public Task RequestWorldVisitAsync(string owner, CancellationToken stop = default) =>
        AuthorizedAsync<object?>(HttpMethod.Post, $"v1/player-save/world-visits/{Uri.EscapeDataString(owner)}", null, stop);

    public Task<BackendGrant> EnterFriendWorldAsync(string owner, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/player-save/world-visits/{Uri.EscapeDataString(owner)}/enter", null, stop);

    public Task RequestWorldMapVisitAsync(string owner, string map, CancellationToken stop = default) =>
        AuthorizedAsync<object?>(HttpMethod.Post, WorldMapAdmissionPath(owner, map), null, stop);

    public Task<BackendGrant> EnterWorldMapAsync(string owner, string map, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, WorldMapAdmissionPath(owner, map) + "/enter", null, stop);

    public Task ResolveWorldVisitAsync(string world, string applicant, bool allow, CancellationToken stop = default, string? map = null) =>
        AuthorizedAsync<object?>(HttpMethod.Put,
            $"{WorldScopePath(world, map)}/visit-requests/{Uri.EscapeDataString(applicant)}",
            new { Allow = allow }, stop);

    public Task CancelWorldVisitRequestAsync(string world, CancellationToken stop = default, string? map = null) =>
        AuthorizedAsync<object?>(HttpMethod.Delete, WorldScopePath(world, map) + "/visit-requests", null, stop);

    public Task<BackendMapVisitPolicy> MapVisitPolicyAsync(string world, string map, CancellationToken stop = default) =>
        AuthorizedAsync<BackendMapVisitPolicy>(HttpMethod.Get, WorldScopePath(world, map) + "/visit-policy", null, stop);

    public Task<BackendMapVisitPolicy> SetMapVisitPolicyAsync(string world, string map, string policy, CancellationToken stop = default) =>
        AuthorizedAsync<BackendMapVisitPolicy>(HttpMethod.Put, WorldScopePath(world, map) + "/visit-policy", new { Policy = policy }, stop);

    public Task SetMapEditorAsync(string world, string map, string account, bool canEdit, CancellationToken stop = default) =>
        AuthorizedAsync<object?>(HttpMethod.Put,
            $"{WorldScopePath(world, map)}/editors/{Uri.EscapeDataString(account)}", new { CanEdit = canEdit }, stop);

    public Task<BackendPersonalWorld> SetWorldVisitPolicyAsync(string world, string policy, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPersonalWorld>(HttpMethod.Put, $"v1/personal-worlds/{Uri.EscapeDataString(world)}/visit-policy",
            new { Policy = policy }, stop);

    private static string WorldScopePath(string world, string? map) =>
        $"v1/personal-worlds/{Uri.EscapeDataString(world)}" + (map is null ? "" : $"/maps/{Uri.EscapeDataString(map)}");

    private static string WorldMapAdmissionPath(string owner, string map) =>
        $"v1/player-save/world-visits/{Uri.EscapeDataString(owner)}/maps/{Uri.EscapeDataString(map)}";

    public Task<BackendGrant> OpenPersonalWorldAsync(string mode, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/personal-worlds/{Uri.EscapeDataString(mode)}/open",
            new { CharacterId = character }, stop);

    public Task<BackendGrant> VisitPersonalWorldAsync(string world, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/personal-worlds/{Uri.EscapeDataString(world)}/visit",
            new { CharacterId = character }, stop);

    public Task<BackendPersonalWorld> SharePersonalWorldWithPartyAsync(string mode, string party, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPersonalWorld>(HttpMethod.Post, $"v1/personal-worlds/{Uri.EscapeDataString(mode)}/party/share",
            new { PartyId = party }, stop);

    public Task<BackendGrant> VisitPartyPersonalWorldAsync(string mode, string party, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/personal-worlds/{Uri.EscapeDataString(mode)}/party/visit",
            new { PartyId = party, CharacterId = character }, stop);

    public Task<BackendGrant> RecoverPersonalWorldAsync(string world, string previousRoom, string character,
        CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/personal-worlds/{Uri.EscapeDataString(world)}/recover",
            new { CharacterId = character, RoomId = previousRoom }, stop);

    /// <summary>Wait for a replacement authority in the same world after losing the old room.</summary>
    public async Task<BackendGrant> WaitForPersonalWorldRecoveryAsync(BackendGrant previous, TimeSpan timeout,
        CancellationToken stop = default)
    {
        if (previous.Room is not { Personal: true, WorldId: { Length: > 0 } world } || previous.Map is null)
            throw new ArgumentException("Only a personal expedition can be recovered here.", nameof(previous));

        using var deadline = CancellationTokenSource.CreateLinkedTokenSource(stop);
        deadline.CancelAfter(timeout);
        try
        {
            while (true)
            {
                try
                {
                    var grant = await RecoverPersonalWorldAsync(world, previous.Room.Id, previous.CharacterId, deadline.Token);
                    if (grant.Room is not { Personal: true, Node.Udp: { Length: > 0 } } room || room.WorldId != world ||
                        string.IsNullOrEmpty(room.Id) || room.Id == previous.Room.Id || grant.CharacterId != previous.CharacterId ||
                        grant.Map is null || string.IsNullOrEmpty(grant.Ticket))
                        throw new InvalidDataException("The backend returned a mismatched personal-world reservation.");
                    grant.GetTicketBytes();
                    return grant;
                }
                catch (BackendException error) when (error.Code == "world_recovering" || (int)error.Status is 429 or 502 or 503 or 504)
                {
                }
                catch (HttpRequestException)
                {
                }
                catch (OperationCanceledException) when (!deadline.IsCancellationRequested)
                {
                    // The per-request HTTP timeout can expire before the recovery window does.
                }
                await Task.Delay(TimeSpan.FromMilliseconds(500), deadline.Token);
            }
        }
        catch (OperationCanceledException) when (!stop.IsCancellationRequested && deadline.IsCancellationRequested)
        {
            throw new TimeoutException("The personal-world authority could not be reached within the recovery window.");
        }
    }

    public async Task LeavePersonalWorldAsync(string world, string character, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete,
            $"v1/personal-worlds/{Uri.EscapeDataString(world)}/presence/{Uri.EscapeDataString(character)}", null, stop);

    public async Task SetPersonalWorldVisitorAsync(string world, string account, bool canEdit, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Put, PersonalWorldVisitorPath(world, account), new { CanEdit = canEdit }, stop);

    public async Task RevokePersonalWorldVisitorAsync(string world, string account, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Delete, PersonalWorldVisitorPath(world, account), null, stop);

    private static string PersonalWorldVisitorPath(string world, string account) =>
        $"v1/personal-worlds/{Uri.EscapeDataString(world)}/visitors/{Uri.EscapeDataString(account)}";
}
