using Astra.Network;

namespace Astra.Game;

public partial class ArenaClient
{
    private BackendCollectionNode[] _visibleCollections = [];

    private void SetCollectionNodes(BackendCollectionNode[] nodes)
    {
        _visibleCollections = nodes;
        _ground.SetCollections(nodes);
    }

    private BackendCollectionNode? NearbyCollection(Position position) => _visibleCollections
        .Where(node => node.Ready && DistanceSquared(node.Position, position) <= (long)node.Radius * node.Radius &&
            CanReachInteraction(position, node.Position))
        .MinBy(node => DistanceSquared(node.Position, position));

    private async Task ClaimCollectionAsync(BackendGrant grant, BackendCollectionNode target)
    {
        var previous = _visibleCollections;
        SetCollectionNodes(previous.Select(node => node.Key == target.Key ? node with { Ready = false } : node).ToArray());
        _hud.ShowFeedback(target.Kind == "chest" ? $"正在打开{target.Name}" : $"正在采集{target.Name}");
        try
        {
            var receipt = await _lobby.ClaimCollectionAsync(grant, target);
            if (!_exiting && ReferenceEquals(grant, _managedGrant))
            {
                if (target.Kind == "chest")
                {
                    _lootVersion++;
                    SetCollectionNodes(_visibleCollections.Where(node => node.Key != target.Key).ToArray());
                }
                _hud.UpdateExplorationProgress(receipt.Progress);
                _hud.ShowFeedback($"已获得 {receipt.Item.Key} × {receipt.Item.Quantity}");
            }
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (!_exiting && ReferenceEquals(grant, _managedGrant))
                SetCollectionNodes(previous);
            throw;
        }
    }
}

public partial class BackendLobby
{
    internal Task<BackendCollectionReceipt> ClaimCollectionAsync(BackendGrant grant, BackendCollectionNode node) =>
        _backend!.ClaimCollectionAsync(grant.Room.Id, grant.CharacterId, node.Key, node.Generation, _lifetime.Token);
}
