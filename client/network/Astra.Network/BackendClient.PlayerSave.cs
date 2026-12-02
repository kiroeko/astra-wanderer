namespace Astra.Network;

public sealed record BackendPlayerPosition(int X, int Y, int Z);

public sealed record BackendPlayerSave(string ProtagonistId, string WorldId, string WorldMode, string ResumeMap,
    int WorldLevel, string ResumeCharacterId, BackendPlayerPosition Position, BackendPlayerPosition SafePosition,
    bool Away, int? Health, string? RevivalPoint, BackendQuest? RequiredQuest,
    BackendQuest[]? ActiveQuests, BackendQuestDialogue? Dialogue, BackendQuest? MainQuest = null,
    long PlayerExperience = 0, int PlayerLevel = 1, int UnlockedWorldLevel = 1, DateTimeOffset? WorldChangeAfter = null,
    string? RevivalMap = null);

public sealed record BackendWorldProgress(long PlayerExperience, int PlayerLevel, int WorldLevel,
    int UnlockedWorldLevel, DateTimeOffset? WorldChangeAfter);

public sealed record BackendQuestDialogue(string Quest, string Step, string Mode, string Scene, string Node);
public sealed record BackendSaveEntry(BackendGrant Grant, BackendQuestDialogue? Dialogue);
public sealed record BackendMainWorld(string WorldId, string Mode, BackendPlayerPosition SafePosition, string? RevivalPoint,
    string? RevivalMap = null);

public sealed record BackendQuest(string Key, string Name, string Kind, string Status, BackendQuestStep? Current,
    bool Playing, bool Required, bool Abandonable, string? RoomVariant, string? Appearance,
    int Count, BackendQuestStep[] Steps, string? WorldId, BackendQuestEntry? Entry, bool EntryAuthorized, long Attempt,
    int BreakthroughLevel = 0, BackendQuestRequirements? Requirements = null, BackendQuestReward? Reward = null,
    BackendQuestArea? Area = null, BackendQuestRewardReceipt? RewardReceipt = null);

public sealed record BackendQuestEntry(string Trigger, BackendQuestEntryLocation? Location);
public sealed record BackendQuestEntryLocation(string Mode, string InteractionKey, BackendPlayerPosition Position, int Radius);

public sealed record BackendQuestStep(string Key, string Text, string Mode, string? Scene, string? Dialogue, BackendQuestReach? Reach,
    int Defeats, string[]? GuardSpawns = null, string[]? WorldObjects = null, string[]? StageGuardSpawns = null,
    BackendQuestInteraction? Interaction = null, bool DungeonClear = false);

public sealed record BackendQuestInteraction(string Key, BackendPlayerPosition Position, int Radius);
public sealed record BackendQuestRegion(string World, string? Map, string? Gate);
public sealed record BackendQuestRequirements(int MinPlayerLevel, BackendQuestRegion[]? Regions);
public sealed record BackendQuestReward(BackendItem[]? Items, IReadOnlyDictionary<string, long>? Currencies);
public sealed record BackendQuestRewardReceipt(BackendItem[]? Items, IReadOnlyDictionary<string, ulong>? Currencies,
    DateTimeOffset GrantedAt, BackendMailAttachment[]? Mailed = null, long? MailId = null);
public sealed record BackendQuestArea(string Mode, BackendQuestAreaBounds Bounds);
public sealed record BackendQuestAreaBounds(BackendPlayerPosition Min, BackendPlayerPosition Max, int MinY, int MaxY);

public sealed record BackendPlayerObjective(string Key, string Name, string Kind, string Event, string? Map, string? Source,
    int Count, int Target, bool Active, DateTimeOffset? StartsAt, DateTimeOffset? EndsAt, DateTimeOffset? CompletedAt);

public sealed record BackendQuestReach(BackendPlayerPosition Position, int Radius);

public sealed record BackendFormation(string Id, string Name, string[] CharacterIds, bool Active,
    IReadOnlyDictionary<string, IReadOnlyDictionary<string, string>>? EquipmentOverrides = null);

public sealed partial class BackendClient
{
    public Task<BackendFormation[]> FormationsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendFormation[]>(HttpMethod.Get, "v1/player-save/formations", null, stop);

    public Task<BackendFormation> SaveFormationAsync(string? id, string name, IReadOnlyList<string> characters,
        CancellationToken stop = default, IReadOnlyDictionary<string, IReadOnlyDictionary<string, string>>? equipmentOverrides = null) =>
        AuthorizedAsync<BackendFormation>(id is null ? HttpMethod.Post : HttpMethod.Put,
            id is null ? "v1/player-save/formations" : $"v1/player-save/formations/{Uri.EscapeDataString(id)}",
            new { Name = name, CharacterIds = characters, EquipmentOverrides = equipmentOverrides }, stop);

    public async Task DeleteFormationAsync(string id, CancellationToken stop = default) =>
        await AuthorizedAsync<object?>(HttpMethod.Delete, $"v1/player-save/formations/{Uri.EscapeDataString(id)}", null, stop);

    public Task<BackendFormation> SelectFormationAsync(string id, CancellationToken stop = default) =>
        AuthorizedAsync<BackendFormation>(HttpMethod.Put, $"v1/player-save/formations/{Uri.EscapeDataString(id)}/active", null, stop);

    public Task<BackendFormation> ApplyRoomFormationAsync(BackendGrant grant, string id, CancellationToken stop = default) =>
        AuthorizedAsync<BackendFormation>(HttpMethod.Put, $"v1/rooms/{Uri.EscapeDataString(grant.Room.Id)}/formation",
            new { character_id = grant.CharacterId, formation_id = id }, stop);

    public Task<BackendPlayerSave> PlayerSaveAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPlayerSave>(HttpMethod.Get, "v1/player-save", null, stop);

    public Task<BackendPlayerObjective[]> PlayerObjectivesAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendPlayerObjective[]>(HttpMethod.Get, "v1/player-save/objectives", null, stop);

    public Task<BackendWorldProgress> SetWorldLevelAsync(int level, CancellationToken stop = default) =>
        AuthorizedAsync<BackendWorldProgress>(HttpMethod.Put, "v1/player-save/world-level", new { level }, stop);

    public Task<BackendSaveEntry> ContinuePlayerAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendSaveEntry>(HttpMethod.Post, "v1/player-save/continue", null, stop);

    public Task<BackendMainWorld[]> MainWorldsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendMainWorld[]>(HttpMethod.Get, "v1/player-save/worlds", null, stop);

    public Task<BackendGrant> EnterMainWorldAsync(string world, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/player-save/worlds/{Uri.EscapeDataString(world)}/enter",
            new { character_id = character }, stop);

    public Task<BackendQuest[]> QuestsAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendQuest[]>(HttpMethod.Get, "v1/quests", null, stop);

    public Task<BackendQuest> AcceptQuestAsync(string quest, CancellationToken stop = default) =>
        AuthorizedAsync<BackendQuest>(HttpMethod.Put, $"v1/quests/{Uri.EscapeDataString(quest)}", null, stop);

    public Task<BackendQuest> AbandonQuestAsync(string quest, CancellationToken stop = default) =>
        AuthorizedAsync<BackendQuest>(HttpMethod.Delete, $"v1/quests/{Uri.EscapeDataString(quest)}", null, stop);

    public Task<BackendGrant> EnterQuestWorldAsync(string quest, string character, long attempt, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post, $"v1/quests/{Uri.EscapeDataString(quest)}/enter-world",
            new { character_id = character, attempt }, stop);

    public Task<BackendQuest> EnterQuestAsync(BackendGrant grant, string quest, long attempt, CancellationToken stop = default) =>
        AuthorizedAsync<BackendQuest>(HttpMethod.Put, $"{RoomQuestPath(grant, quest)}/participation",
            new { character_id = grant.CharacterId, attempt }, stop);

    public Task<BackendQuest> ExitQuestAsync(BackendGrant grant, string quest, long attempt, bool confirmRestart, CancellationToken stop = default) =>
        AuthorizedAsync<BackendQuest>(HttpMethod.Delete, $"{RoomQuestPath(grant, quest)}/participation",
            new { character_id = grant.CharacterId, attempt, confirm_restart = confirmRestart }, stop);

    public Task<BackendQuest> InteractToEnterQuestAsync(BackendGrant grant, string quest, string interactionKey, long attempt, CancellationToken stop = default) =>
        AuthorizedAsync<BackendQuest>(HttpMethod.Put, $"{RoomQuestPath(grant, quest)}/participation",
            new { character_id = grant.CharacterId, interaction_key = interactionKey, attempt }, stop);

    public Task<BackendQuest> BeginQuestDialogueAsync(BackendGrant grant, string quest, string step, long attempt, CancellationToken stop = default) =>
        AuthorizedAsync<BackendQuest>(HttpMethod.Put, $"{RoomQuestPath(grant, quest)}/steps/{Uri.EscapeDataString(step)}/dialogue",
            new { character_id = grant.CharacterId, attempt }, stop);

    public Task<BackendQuest> CompleteQuestStepAsync(BackendGrant grant, string quest, string step, long attempt,
        CancellationToken stop = default, string? interactionKey = null) =>
        AuthorizedAsync<BackendQuest>(HttpMethod.Put, $"{RoomQuestPath(grant, quest)}/steps/{Uri.EscapeDataString(step)}/complete",
            new { character_id = grant.CharacterId, attempt, interaction_key = interactionKey }, stop);

    private sealed record RevivalReply(BackendGrant? Grant);

    public async Task<BackendGrant?> ReviveAsync(BackendGrant grant, string request, CancellationToken stop = default) =>
        (await AuthorizedAsync<RevivalReply>(HttpMethod.Put, $"v1/rooms/{Uri.EscapeDataString(grant.Room.Id)}/revive",
            new { character_id = grant.CharacterId }, stop, request)).Grant;

    public async Task ActivateRevivalPointAsync(BackendGrant grant, string point, CancellationToken stop = default) =>
        await AuthorizedAsync<object>(HttpMethod.Put,
            $"v1/rooms/{Uri.EscapeDataString(grant.Room.Id)}/revival-points/{Uri.EscapeDataString(point)}",
            new { character_id = grant.CharacterId }, stop);

    private static string RoomQuestPath(BackendGrant grant, string quest) =>
        $"v1/rooms/{Uri.EscapeDataString(grant.Room.Id)}/quests/{Uri.EscapeDataString(quest)}";
}
