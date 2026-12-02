namespace Astra.Network;

public sealed record BackendCollectionNode(string Key, string Name, string Kind, Position Position, int Radius,
    long Generation, bool Ready, DateTimeOffset? AvailableAt, bool Locked = false, BackendItem? PreviewItem = null, int Height = 0);

public sealed record BackendCollectionReceipt(string Id, string Node, long Generation, BackendItem Item,
    BackendProgress Progress, DateTimeOffset? AvailableAt, BackendDelivery? Delivery = null);

public sealed partial class BackendClient
{
    public Task<BackendCollectionReceipt> ClaimCollectionAsync(string room, string character, string node, long generation,
        CancellationToken stop = default) => AuthorizedAsync<BackendCollectionReceipt>(HttpMethod.Post,
        $"v1/rooms/{Uri.EscapeDataString(room)}/collections/{Uri.EscapeDataString(node)}/claim",
        new { CharacterId = character, Generation = generation }, stop);
}
