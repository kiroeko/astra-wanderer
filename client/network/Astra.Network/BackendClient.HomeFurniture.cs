namespace Astra.Network;

public sealed record BackendFurnitureType(string Item, string Name);
public sealed record BackendFurniture(string Id, string Item, Position Position, int Heading, bool Reclaimable = false);
public sealed record BackendHomeDecorations(bool CanEdit, BackendFurniture[] Furniture);
public sealed record BackendFurnitureReceipt(string Id, string Operation, BackendFurniture Furniture);

public sealed partial class BackendClient
{
    public Task<BackendFurnitureReceipt> PlaceHomeFurnitureAsync(string room, string character, string request,
        string item, Position position, int heading, CancellationToken stop = default) =>
        AuthorizedAsync<BackendFurnitureReceipt>(HttpMethod.Post, $"v1/rooms/{Uri.EscapeDataString(room)}/home-furniture",
            new { CharacterId = character, Operation = "place", Item = item, Position = new { position.X, position.Z }, Heading = heading },
            stop, request);

    public Task<BackendFurnitureReceipt> ReclaimHomeFurnitureAsync(string room, string character, string request,
        string furniture, CancellationToken stop = default) =>
        AuthorizedAsync<BackendFurnitureReceipt>(HttpMethod.Post, $"v1/rooms/{Uri.EscapeDataString(room)}/home-furniture",
            new { CharacterId = character, Operation = "reclaim", FurnitureId = furniture }, stop, request);
}
