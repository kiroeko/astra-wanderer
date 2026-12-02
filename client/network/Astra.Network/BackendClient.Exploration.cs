using System.Text.Json;

namespace Astra.Network;

public sealed record BackendMapRect(Position Min, Position Max);
public sealed record BackendPortal(string Key, string Name, Position Position, int Radius);
public sealed record BackendRevivalPoint(string Key, Position Position, int Radius, bool Automatic = false);
public sealed record BackendWorldObject(string Key, string Name, Position Position, int Radius, bool Active);
public sealed record BackendWorldObjectReceipt(string Id, string WorldId, string MapKey, string ObjectKey, bool Active, ulong Revision);
public sealed record BackendMap(string Key, string Name, BackendMapRect Bounds, Position Camp, bool Indoor,
    int CellSize, string Revision, BackendItem? PreviewGuardDrop = null, bool PuzzleDoors = false,
    Dictionary<uint, BackendProjectileSkill>? RangedSkills = null, BackendSpatialMap? Spatial = null,
    bool ForbidCharacterSwitch = false, uint[]? NoGuardLootPreview = null, bool Home = false,
    BackendFurnitureType[]? FurnitureItems = null, BackendRevivalPoint[]? RevivalPoints = null);
public readonly record struct BackendMapCell(int X, int Z);
public sealed record BackendMapBlocker(uint Id, BackendMapRect Bounds, string? Mechanism = null);
internal sealed record BackendCollisionPage(string Map, string Revision, int X, int Z, int Offset, int NextOffset,
    BackendMapBlocker[] Blockers);
public sealed record BackendLoot(string Id, Position Position, BackendItem Item,
    string SourceRoom = "", ulong RoomEpoch = 0, ulong DefeatTick = 0, uint GuardActor = 0, int Height = 0, uint Space = 0);
public sealed record BackendProgress(int Level, long Experience);
public sealed record BackendExploration(BackendProgress Progress, BackendLoot[] Drops, BackendCollectionNode[] Nodes,
    BackendHomeDecorations? Home = null, BackendDungeonCompletion? Dungeon = null, BackendDungeonRun? DungeonRun = null);
public sealed record BackendPickup(string Id, BackendItem Item, BackendProgress Progress);
public sealed record BackendPickupIntent(BackendPickup? Receipt);

public static class ExplorationPortalView
{
    private static readonly JsonSerializerOptions Json = new(JsonSerializerDefaults.Web);

    /// <summary>Read the portals in the client's last committed area of interest.</summary>
    public static BackendPortal[] ReadVisiblePortals(this GameClient client)
    {
        var portals = new List<BackendPortal>();
        foreach (var (key, data) in client.Records)
        {
            if (key.Collection == "portals")
                portals.Add(JsonSerializer.Deserialize<BackendPortal>(data.Span, Json)
                    ?? throw new InvalidDataException("Missing exploration portal data."));
        }
        return portals.ToArray();
    }

    public static BackendWorldObject[] ReadVisibleWorldObjects(this StateGraphBinding<WorldObjectsGraphMechanism> view) =>
        view.Roots.Values.Select(node => new BackendWorldObject(node.Key, node.Name,
            new Position(checked((int)node.X), checked((int)node.Z)), checked((int)node.Radius), node.Active)).ToArray();
}

public sealed partial class BackendClient
{
    private const int CollisionPageSize = 512;
    private const int MaxMapBlockers = 65_536;

    /// <summary>Create a bounded collision stream for one room client.</summary>
    public MapCollisionStream? CreateMapCollision(BackendMap? map) => map is null || map.Spatial is not null ? null :
        new(map, (cell, stop) => FetchMapCollisionAsync(map, cell, stop));

    public async Task<BackendSceneIndex> FetchSceneIndexAsync(BackendMap map, CancellationToken stop = default)
    {
        if (map.Spatial is null)
            throw new ArgumentException("The map does not supply spatial scenes.", nameof(map));
        var path = $"v1/exploration/maps/{Uri.EscapeDataString(map.Key)}/{Uri.EscapeDataString(map.Revision)}/scenes";
        var result = await SendAsync<BackendSceneIndex>(HttpMethod.Get, path, null, null, stop).ConfigureAwait(false);
        if (result is null || result.Revision != map.Revision || result.Chunks is null ||
            result.Chunks.Length is 0 or > 32_768 || result.Terrain?.Detail is null || result.Terrain.Proxy is null ||
            result.Areas is null || result.PrefetchLinks is null)
            throw new InvalidDataException("Invalid scene index or map revision.");
        return result;
    }

    /// <summary>Load all pages of one immutable ground collision cell, in authored order.</summary>
    public async Task<BackendMapBlocker[]> FetchMapCollisionAsync(BackendMap map, BackendMapCell cell,
        CancellationToken stop = default)
    {
        var path = $"v1/exploration/maps/{Uri.EscapeDataString(map.Key)}/{Uri.EscapeDataString(map.Revision)}/collision";
        var blockers = new List<BackendMapBlocker>();
        for (var offset = 0; ; offset = blockers.Count)
        {
            var page = await SendAsync<BackendCollisionPage>(HttpMethod.Get,
                FormattableString.Invariant($"{path}/{cell.X}/{cell.Z}/{offset}"), null, null, stop).ConfigureAwait(false);
            if (page is null || page.Map != map.Key || page.Revision != map.Revision || page.X != cell.X ||
                page.Z != cell.Z || page.Offset != offset || page.Blockers is null || page.Blockers.Length > CollisionPageSize ||
                (page.NextOffset != 0 && (page.Blockers.Length != CollisionPageSize ||
                    page.NextOffset != offset + CollisionPageSize || page.NextOffset >= MaxMapBlockers)))
                throw new InvalidDataException("The backend returned an invalid collision page.");
            var last = blockers.Count == 0 ? 0 : blockers[^1].Id;
            foreach (var blocker in page.Blockers)
            {
                if (blocker is null || blocker.Id <= last || blocker.Id > MaxMapBlockers || blocker.Bounds is null ||
                    blocker.Mechanism is { } mechanism && (!map.PuzzleDoors || !MapCollisionStream.ValidMechanism(mechanism)) ||
                    !MapCollisionStream.BlockerInCell(map, cell, blocker.Bounds))
                    throw new InvalidDataException("The collision page contains an invalid blocker or order.");
                last = blocker.Id;
                blockers.Add(blocker);
            }
            if (page.NextOffset == 0)
                return blockers.ToArray();
        }
    }

    public Task<BackendExploration> ExplorationAsync(string room, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendExploration>(HttpMethod.Get,
            $"v1/rooms/{Uri.EscapeDataString(room)}/exploration?character_id={Uri.EscapeDataString(character)}", null, stop);

    public Task<BackendPickup> PickUpAsync(string room, string character, string drop, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPickup>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/loot/{Uri.EscapeDataString(drop)}/pickup",
            new { CharacterId = character }, stop);

    public Task PreparePickupAsync(string room, string character, string request, ulong roomEpoch, uint guardActor,
        ulong afterTick, ulong observedDefeatTick, CancellationToken stop = default) => AuthorizedAsync<object>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/loot-intents/{Uri.EscapeDataString(request)}",
            new { CharacterId = character, RoomEpoch = roomEpoch, GuardActor = guardActor, AfterTick = afterTick, ObservedDefeatTick = observedDefeatTick }, stop);

    public Task<BackendPickupIntent> ResolvePickupAsync(string room, string character, string request, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPickupIntent>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/loot-intents/{Uri.EscapeDataString(request)}/pickup",
            new { CharacterId = character }, stop);

    public Task<BackendGrant> TraverseAsync(string room, string character, string portal, string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/portals/{Uri.EscapeDataString(portal)}",
            new { CharacterId = character }, stop, requestId);

    public Task<BackendWorldObjectReceipt> ActivateWorldObjectAsync(string room, string character, string objectKey,
        string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendWorldObjectReceipt>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/world-objects/{Uri.EscapeDataString(objectKey)}",
            new { CharacterId = character }, stop, requestId);
}
