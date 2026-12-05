namespace Astra.Network;

public sealed record BackendGrowthStats(int MaxHealth, int AttackDamage, int AttackRange, int MoveUnitsPerTick,
    int RangedDamageBonus);

public sealed record BackendEquippedItem(string Slot, string Item, string Name, string InstanceId, int Level, string? Path = null);
public sealed record BackendEquipmentUpgrade(string Material, long Quantity, bool Available);
public sealed record BackendEquipmentOption(string Slot, string Item, string Name, string Material, long Quantity, bool Owned,
    bool Available, string? InstanceId, int Level, BackendEquipmentUpgrade? Upgrade);
public sealed record BackendCharacterAcquisition(string Template, string Name, string Material, long Quantity, bool Available,
    long CopiesReceived);
public sealed record BackendExperienceMaterial(string Key, long Experience, long Quantity);
public sealed record BackendGrowthSkill(string Key, string Name, uint Action, int Level, int MaxLevel, int DamageBonus,
    BackendItem Cost, bool Available);
public sealed record BackendConstellation(string Material, long Quantity, bool Available);
public sealed record BackendGrowth(string CharacterId, int Level, long Experience, int Refinement, long CopiesReceived,
    long Favor, long ControlledSeconds, BackendConstellation? Constellation,
    BackendEquippedItem[] Equipment, BackendEquipmentOption[] Options, BackendGrowthStats Stats, bool ChargedBow,
    BackendCharacterAcquisition[] Acquisitions, BackendExperienceMaterial[] ExperienceMaterials, BackendGrowthSkill[] Skills,
    string Element, string Path);
public sealed record BackendAcquiredCharacter(string CharacterId, string Template, long CopiesReceived, bool Created,
    BackendItem? Item, string? Currency, long Points);

public sealed partial class BackendClient
{
    private static string GrowthPath(string character) => $"v1/characters/{Uri.EscapeDataString(character)}/growth";
    public Task<BackendGrowth> GrowthAsync(string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrowth>(HttpMethod.Get, GrowthPath(character), null, stop);

    public Task<BackendGrowth> EquipAsync(string character, string slot, string item, string requestId,
        CancellationToken stop = default) => AuthorizedAsync<BackendGrowth>(HttpMethod.Post, GrowthPath(character) + "/equipment",
        new { slot, item }, stop, requestId);

    public Task<BackendGrowth> UpgradeEquipmentAsync(string character, string instance, string requestId,
        CancellationToken stop = default) => AuthorizedAsync<BackendGrowth>(HttpMethod.Post,
        GrowthPath(character) + $"/equipment/{Uri.EscapeDataString(instance)}/upgrade", null, stop, requestId);

    public Task<BackendGrowth> DestroyEquipmentAsync(string character, string instance, string requestId,
        CancellationToken stop = default) => AuthorizedAsync<BackendGrowth>(HttpMethod.Post,
        GrowthPath(character) + $"/equipment/{Uri.EscapeDataString(instance)}/destroy", null, stop, requestId);

    public Task<BackendGrowth> ApplyExperienceMaterialAsync(string character, string item, long quantity, string requestId,
        CancellationToken stop = default) => AuthorizedAsync<BackendGrowth>(HttpMethod.Post, GrowthPath(character) + "/experience",
        new { item, quantity }, stop, requestId);

    public Task<BackendAcquiredCharacter> AcquireCharacterAsync(string character, string template, string requestId,
        CancellationToken stop = default) => AuthorizedAsync<BackendAcquiredCharacter>(HttpMethod.Post, GrowthPath(character) + "/acquire",
        new { Template = template }, stop, requestId);

    public Task<BackendGrowth> IncreaseConstellationAsync(string character, string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrowth>(HttpMethod.Post, GrowthPath(character) + "/constellation", null, stop, requestId);

    public Task<BackendGrowth> UpgradeCharacterSkillAsync(string character, string skill, string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrowth>(HttpMethod.Post, GrowthPath(character) + $"/skills/{Uri.EscapeDataString(skill)}/upgrade", null, stop, requestId);
}
