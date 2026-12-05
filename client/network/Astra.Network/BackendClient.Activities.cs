namespace Astra.Network;

public sealed record BackendActivity(string Key, string Name, int Players, bool Solo, bool Multiplayer,
    BackendDungeon? Dungeon = null, int WorldPartyCapacity = 0);
public sealed record BackendDungeon(BackendDungeonEntrance[]? Entrances, string[]? Guards = null, BackendDungeonRewardRule? Reward = null,
    BackendDungeonInteraction[]? Interactions = null, BackendDungeonMechanism[]? Mechanisms = null, BackendDungeonLineup? Lineup = null);
public sealed record BackendDungeonLineup(int Slots, BackendDungeonTrial[]? Trials, string[]? LockedSlots);
public sealed record BackendDungeonTrial(string Key, string Template);
public sealed record BackendDungeonSlot(string? CharacterId = null, string? Trial = null);
public sealed record BackendDungeonSelection(string? FormationId = null, BackendDungeonSlot[]? Slots = null, int Active = 0);
public sealed record BackendDungeonInteraction(string Key, Position Position, int Radius, byte SwitchToSlot = 0);
public sealed record BackendDungeonMechanism(string Key, Position Position, int Radius, bool StartsActive = false, bool? TargetActive = null, byte SwitchToSlot = 0);
public sealed record BackendDungeonRewardPoint(Position Position, int Radius);
public sealed record BackendDungeonAssets(Dictionary<string, long>? Currencies, BackendItem? Item);
public sealed record BackendDungeonRewardRule(string Delivery, BackendDungeonAssets Grant, BackendDungeonAssets? Cost,
    BackendDungeonRewardPoint? Point, long StaminaCost = 0);
public sealed record BackendDungeonRewardReceipt(string Id, BackendDungeonAssets Grant, BackendDungeonAssets? Cost,
    DateTimeOffset ClaimedAt, BackendDelivery Delivery, long StaminaCost = 0);
public sealed record BackendDungeonReward(BackendDungeonRewardRule Rule, BackendDungeonRewardReceipt? Receipt);
public sealed record BackendDungeonCompletion(DateTimeOffset ClearedAt, BackendDungeonReward? Reward, DateTimeOffset ClaimUntil);
public sealed record BackendDungeonRun(string Phase, ulong DeadlineTick = 0, string? Objective = null, bool Ghost = false,
    string? Reason = null, IReadOnlyDictionary<string, bool>? Mechanisms = null);
public sealed record BackendDungeonEntrance(string Key, string Map, Position Position, int Radius);
public sealed record BackendDungeonPartyMember(string AccountId, string? CharacterId, bool Accepted);
public sealed record BackendDungeonParty(string Id, string OwnerId, string WorldId, string SourceRoom, string SourceMap,
    string Activity, string Entrance, DateTimeOffset InviteUntil, DateTimeOffset ReadyUntil, bool Started, string? ActivityRoom,
    DateTimeOffset? EndedAt, BackendDungeonPartyMember[] Members);
public sealed record BackendActivityEntry(BackendGrant? Grant, BackendMatch? Match);

public sealed partial class BackendClient
{
    public Task<BackendActivity[]> ActivitiesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendActivity[]>(HttpMethod.Get, "v1/activities", null, stop);

    public Task<BackendActivityEntry> EnterActivityAsync(string activity, bool multiplayer, string? party = null,
        CancellationToken stop = default, BackendDungeonSelection? lineup = null) =>
        AuthorizedAsync<BackendActivityEntry>(HttpMethod.Post, $"v1/activities/{Uri.EscapeDataString(activity)}/enter",
            new { Play = multiplayer ? "multiplayer" : "solo", PartyId = party ?? "", Lineup = lineup }, stop);

    public Task<BackendDungeonParty[]> DungeonPartiesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendDungeonParty[]>(HttpMethod.Get, "v1/dungeon-parties", null, stop);

    public Task<BackendDungeonParty> AcceptDungeonInviteAsync(string party, CancellationToken stop = default) =>
        AuthorizedAsync<BackendDungeonParty>(HttpMethod.Post, $"v1/dungeon-parties/{Uri.EscapeDataString(party)}/accept", null, stop);

    public Task LeaveDungeonPreparationAsync(string party, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Delete, $"v1/dungeon-parties/{Uri.EscapeDataString(party)}/membership", null, stop);

    public Task<BackendDungeonParty> InviteDungeonPartyAsync(BackendGrant current, string activity, string entrance,
        IReadOnlyList<string> guests, string request, CancellationToken stop = default) =>
        AuthorizedAsync<BackendDungeonParty>(HttpMethod.Post, DungeonPartyPath(current.Room.Id),
            new { current.CharacterId, Activity = activity, Entrance = entrance, Guests = guests }, stop, request);

    public Task<BackendDungeonParty> SetDungeonReadyAsync(BackendGrant current, string party, bool ready,
        CancellationToken stop = default, BackendDungeonSelection? lineup = null) =>
        AuthorizedAsync<BackendDungeonParty>(HttpMethod.Put, DungeonPartyPath(current.Room.Id, party, "ready"),
            new { current.CharacterId, Ready = ready, Lineup = lineup }, stop);

    public Task<BackendDungeonParty> StartDungeonPartyAsync(BackendGrant current, string party, CancellationToken stop = default) =>
        AuthorizedAsync<BackendDungeonParty>(HttpMethod.Post, DungeonPartyPath(current.Room.Id, party, "start"),
            new { current.CharacterId }, stop);

    public Task<BackendGrant> EnterDungeonPartyAsync(BackendGrant current, string party, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Put, DungeonPartyPath(current.Room.Id, party, "enter"),
            new { current.CharacterId }, stop);

    public Task<BackendGrant> ExitActivityAsync(BackendGrant current, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Put, $"v1/rooms/{Uri.EscapeDataString(current.Room.Id)}/activity-exit",
            new { current.CharacterId }, stop);

    public Task<BackendDungeonRewardReceipt> ClaimDungeonRewardAsync(BackendGrant current, CancellationToken stop = default) =>
        AuthorizedAsync<BackendDungeonRewardReceipt>(HttpMethod.Put,
            $"v1/rooms/{Uri.EscapeDataString(current.Room.Id)}/dungeon-reward", new { current.CharacterId }, stop);

    public Task InteractWithDungeonObjectiveAsync(BackendGrant current, string objective, bool? active = null,
        CancellationToken stop = default) =>
        AuthorizedAsync<Dictionary<string, bool>>(HttpMethod.Put,
            $"v1/rooms/{Uri.EscapeDataString(current.Room.Id)}/dungeon-objective",
            new { current.CharacterId, Objective = objective, Active = active }, stop);

    private static string DungeonPartyPath(string room, string? party = null, string action = "")
    {
        var path = $"v1/rooms/{Uri.EscapeDataString(room)}/dungeon-parties";
        return party is null ? path : $"{path}/{Uri.EscapeDataString(party)}/{action}";
    }
}
