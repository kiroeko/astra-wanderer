using Astra.Network;

namespace Astra.Game;

public partial class ArenaClient
{
    private BackendCollectionNode[] _visibleCollections = [];
    private readonly HashSet<(string Key, long Generation)> _claimingCollections = [];

    private void SetCollectionNodes(BackendCollectionNode[] nodes)
    {
        _visibleCollections = nodes;
        RedrawAvailableCollections();
    }

    private void RedrawAvailableCollections() =>
        _ground.SetCollections(_visibleCollections.Where(node => !_claimingCollections.Contains((node.Key, node.Generation))).ToArray());

    private BackendCollectionNode? NearbyCollection(Position position) => _visibleCollections
        .Where(node => node.Ready && !_claimingCollections.Contains((node.Key, node.Generation)) &&
            DistanceSquared(node.Position, position) <= (long)node.Radius * node.Radius &&
            CanReachInteraction(position, node.Position))
        .MinBy(node => DistanceSquared(node.Position, position));

    private async Task ClaimCollectionAsync(BackendGrant grant, BackendCollectionNode target)
    {
        var key = (target.Key, target.Generation);
        if (!_claimingCollections.Add(key))
            return;
        var generation = _explorationGeneration;
        var pending = _lobby.BeginItemAcquisition(grant.CharacterId, target.PreviewItem);
        _lootVersion++;
        RedrawAvailableCollections();
        _hud.ShowFeedback(target.PreviewItem is { } item
            ? $"取得 {item.Key} × {item.Quantity} · 待确认" : $"{target.Name} · 待确认");
        var confirmed = false;
        try
        {
            var receipt = await _lobby.ClaimCollectionAsync(grant, target);
            confirmed = true;
            if (IsCurrentExploration(grant, generation))
            {
                _visibleCollections = Array.FindAll(_visibleCollections, node => (node.Key, node.Generation) != key);
                _hud.UpdateExplorationProgress(receipt.Progress);
                _hud.ShowFeedback(receipt.Delivery is { } delivery ? BackendLobby.DescribeDelivery(delivery) :
                    $"已获得 {receipt.Item.Key} × {receipt.Item.Quantity}");
            }
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (IsCurrentExploration(grant, generation))
            {
                if (error is BackendException { Code: "collection_unavailable" })
                    _visibleCollections = Array.FindAll(_visibleCollections, node => (node.Key, node.Generation) != key);
                _hud.ShowFeedback(BackendLobby.Describe(error));
            }
        }
        finally
        {
            _lobby.FinishItemAcquisition(pending, confirmed);
            if (IsCurrentExploration(grant, generation))
            {
                _claimingCollections.Remove(key);
                _lootVersion++;
                _explorationPollDue = 0;
                RedrawAvailableCollections();
            }
        }
    }
}

public partial class BackendLobby
{
    internal Task<BackendCollectionReceipt> ClaimCollectionAsync(BackendGrant grant, BackendCollectionNode node) =>
        ConfirmItemAcquisitionAsync((backend, stop) =>
            backend.ClaimCollectionAsync(grant.Room.Id, grant.CharacterId, node.Key, node.Generation, stop));
}
