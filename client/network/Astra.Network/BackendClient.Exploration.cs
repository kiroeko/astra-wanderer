namespace Astra.Network;

public sealed record BackendMapRect(Position Min, Position Max);
public sealed record BackendPortal(string Key, string Name, Position Position, int Radius);
public sealed record BackendMap(string Key, string Name, BackendMapRect Bounds, Position Camp, bool Indoor,
    BackendMapRect[]? Blockers, BackendPortal[]? Portals);
public sealed record BackendLoot(string Id, Position Position, BackendItem Item, long Experience);
public sealed record BackendProgress(int Level, long Experience);
public sealed record BackendExploration(BackendProgress Progress, BackendLoot[] Drops);
public sealed record BackendPickup(string Id, BackendItem Item, long Experience, BackendProgress Progress);

public sealed partial class BackendClient
{
    public Task<BackendExploration> ExplorationAsync(string room, string character, CancellationToken stop = default) =>
        AuthorizedAsync<BackendExploration>(HttpMethod.Get,
            $"v1/rooms/{Uri.EscapeDataString(room)}/exploration?character_id={Uri.EscapeDataString(character)}", null, stop);

    public Task<BackendPickup> PickUpAsync(string room, string character, string drop, CancellationToken stop = default) =>
        AuthorizedAsync<BackendPickup>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/loot/{Uri.EscapeDataString(drop)}/pickup",
            new { CharacterId = character }, stop);

    public Task<BackendGrant> TraverseAsync(string room, string character, string portal, string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendGrant>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/portals/{Uri.EscapeDataString(portal)}",
            new { CharacterId = character }, stop, requestId);
}
