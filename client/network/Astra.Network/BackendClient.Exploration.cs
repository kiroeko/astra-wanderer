using System.Text.Json;

namespace Astra.Network;

public sealed record BackendMapRect(Position Min, Position Max);
public sealed record BackendPortal(string Key, string Name, Position Position, int Radius);
public sealed record BackendWorldObject(string Key, string Name, Position Position, int Radius, bool Active);
public sealed record BackendWorldObjectReceipt(string Id, string WorldId, string MapKey, string ObjectKey, bool Active, ulong Revision);
public sealed record BackendMap(string Key, string Name, BackendMapRect Bounds, Position Camp, bool Indoor,
    int CellSize, BackendMapRect[]? Blockers);
public sealed record BackendLoot(string Id, Position Position, BackendItem Item, long Experience);
public sealed record BackendProgress(int Level, long Experience);
public sealed record BackendExploration(BackendProgress Progress, BackendLoot[] Drops);
public sealed record BackendPickup(string Id, BackendItem Item, long Experience, BackendProgress Progress);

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

    public static BackendWorldObject[] ReadVisibleWorldObjects(this GameClient client)
    {
        var objects = new List<BackendWorldObject>();
        foreach (var (key, data) in client.Records)
        {
            if (key.Collection == "world_objects")
                objects.Add(JsonSerializer.Deserialize<BackendWorldObject>(data.Span, Json)
                    ?? throw new InvalidDataException("Missing expedition world object data."));
        }
        return objects.ToArray();
    }
}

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

    public Task<BackendWorldObjectReceipt> ActivateWorldObjectAsync(string room, string character, string objectKey,
        string requestId, CancellationToken stop = default) =>
        AuthorizedAsync<BackendWorldObjectReceipt>(HttpMethod.Post,
            $"v1/rooms/{Uri.EscapeDataString(room)}/world-objects/{Uri.EscapeDataString(objectKey)}",
            new { CharacterId = character }, stop, requestId);
}
