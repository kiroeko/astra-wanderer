using Astra.Network;

namespace Astra.Game;

public partial class ArenaClient
{
    private const int PickupDistance = 1_500;
    private BackendLoot[] _visibleLoot = [];
    private readonly HashSet<string> _claimingLoot = [];
    private BackendPortal[] _visiblePortals = [];
    private BackendWorldObject[] _visibleWorldObjects = [];
    private StateGraphBinding<WorldObjectsGraphMechanism>? _worldObjectView;
    private bool _worldObjectsDirty;
    private ulong? _portalRecordsTick;
    private double _explorationPollDue;
    private bool _pollingExploration;
    private bool _interacting;
    private bool _traversing;
    private int _lootVersion;
    private int _explorationGeneration;
    private (BackendGrant Grant, string Portal, string Request)? _pendingPassage;
    private (BackendGrant Grant, string Key, string Request)? _pendingWorldObject;

    private void ResetExplorationInteraction()
    {
        _explorationGeneration++;
        _visibleLoot = [];
        _claimingLoot.Clear();
        _claimingCollections.Clear();
        _lootVersion++;
        ResetLootPreviews();
        _visiblePortals = [];
        _visibleWorldObjects = [];
        SetCollectionNodes([]);
        ResetHomeFurniture();
        ResetDungeonReward();
        _dungeonRun = null;
        _worldObjectView?.Dispose();
        _worldObjectView = _client is { } client && _managedGrant?.Map is { Spatial: null } ? WorldObjectsGraph.Bind(client) : null;
        if (_worldObjectView is { } view)
            view.Updated += _ => _worldObjectsDirty = true;
        _worldObjectsDirty = true;
        _portalRecordsTick = null;
        _explorationPollDue = 0;
        _pendingPassage = null;
        _pendingWorldObject = null;
        _hud.UpdateExplorationProgress(null);
        _hud.SetInteraction(null);
    }

    private bool IsCurrentExploration(BackendGrant grant, int generation) =>
        !_exiting && generation == _explorationGeneration && ReferenceEquals(grant, _managedGrant);

    private void UpdateExplorationInteraction(double delta)
    {
        if (_managedGrant is not { Map: not null } grant)
            return;
        if (_client is { State: ClientState.Active, RecordsReady: true } client)
        {
            if (_portalRecordsTick != client.RecordsTick)
            {
                _visiblePortals = client.ReadVisiblePortals();
                _portalRecordsTick = client.RecordsTick;
                _ground.SetPortals(_visiblePortals);
            }
            if (_worldObjectsDirty)
            {
                _worldObjectsDirty = false;
                _visibleWorldObjects = _worldObjectView?.ReadVisibleWorldObjects() ?? [];
                _ground.SetWorldObjects(_visibleWorldObjects);
            }
        }
        else if (_portalRecordsTick.HasValue)
        {
            _portalRecordsTick = null;
            _visiblePortals = [];
            _visibleWorldObjects = [];
            _ground.SetPortals(_visiblePortals);
            _ground.SetWorldObjects(_visibleWorldObjects);
            SetCollectionNodes([]);
        }
        TickGuardLootPreviews(delta);
        _explorationPollDue -= delta;
        if (_explorationPollDue <= 0 && !_pollingExploration && !_interacting && !_changingFurniture)
            PollExploration(grant);

        _hud.SetInteraction(InteractionLabel());
        UpdateFurniturePlacement(grant);
    }

    private string? InteractionLabel()
    {
        if (_interacting || _lobby.Visible)
            return null;
        if (_pendingPassage is not null)
            return "重试传送";
        if (!InteractionPosition(out var position))
            return null;
        if (NearbyDungeonReward(position) is { } reward)
            return reward.Rule.Cost is null ? "领取秘境奖励" : "兑换秘境奖励";
        var loot = NearbyLoot(position);
        if (loot is not null || NearbyLootPreview(position) is not null)
            return "拾取";
        if (NearbyCollection(position) is { } node)
            return node.Kind == "chest" ? $"打开{node.Name}" : $"采集{node.Name}";
        if (NearbyWorldObject(position) is { } target)
            return $"启动{target.Name}";
        if (_managedGrant is { } grant && NearbyRevivalPoint(grant, position) is not null)
            return "使用重生信标";
        var portal = NearbyPortal(position);
        return portal is null ? null : portal.Name;
    }

    private async void PollExploration(BackendGrant grant)
    {
        var version = _lootVersion;
        _pollingExploration = true;
        _explorationPollDue = 1.5;
        try
        {
            var status = await _lobby.ExplorationAsync(grant);
            if (_exiting || _interacting || _changingFurniture || version != _lootVersion || !ReferenceEquals(grant, _managedGrant))
                return;
            _visibleLoot = AcceptCanonicalExplorationLoot(grant, status.Drops);
            RedrawAvailableLoot();
            SetCollectionNodes(status.Nodes);
            _homeDecorations = status.Home;
            _ground.SetFurniture(status.Home?.Furniture ?? []);
            SetDungeonCompletion(grant, status.Dungeon);
            _dungeonRun = status.DungeonRun;
            _hud.UpdateExplorationProgress(status.Progress);
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            _explorationPollDue = 4;
        }
        finally { _pollingExploration = false; }
    }

    private bool InteractionPosition(out Position position)
    {
        position = default;
        if (_client?.State != ClientState.Active || !_client.TryRenderLocal(out var actor) || actor.State.Health <= 0)
            return false;
        position = actor.State.Position;
        return true;
    }

    private BackendLoot? NearbyLoot(Position position) => _visibleLoot
        .Where(loot => !_claimingLoot.Contains(loot.Id) && DistanceSquared(loot.Position, position) <= PickupDistance * PickupDistance &&
            CanReachInteraction(position, loot.Position))
        .MinBy(loot => DistanceSquared(loot.Position, position));

    private BackendPortal? NearbyPortal(Position position) => _visiblePortals
        .Where(portal => DistanceSquared(portal.Position, position) <= (long)portal.Radius * portal.Radius &&
            CanReachInteraction(position, portal.Position))
        .MinBy(portal => DistanceSquared(portal.Position, position));

    private BackendWorldObject? NearbyWorldObject(Position position) => _visibleWorldObjects
        .Where(item => !item.Active && DistanceSquared(item.Position, position) <= (long)item.Radius * item.Radius &&
            CanReachInteraction(position, item.Position))
        .MinBy(item => DistanceSquared(item.Position, position));

    private BackendRevivalPoint? NearbyRevivalPoint(BackendGrant grant, Position position) => !_lobby.OwnsRoomWorld(grant) ? null :
        grant.Map?.RevivalPoints?
            .Where(point => !point.Automatic && DistanceSquared(point.Position, position) <= (long)point.Radius * point.Radius)
            .MinBy(point => DistanceSquared(point.Position, position));

    private bool CanReachInteraction(Position from, Position to) => _client?.MapCollision is { } terrain &&
        terrain.TryReadSegment(from, to, out var blockers) && CombatPreview.TerrainFraction(from, to, blockers) >= 1;

    private static long DistanceSquared(Position a, Position b)
    {
        var x = (long)a.X - b.X;
        var z = (long)a.Z - b.Z;
        return x * x + z * z;
    }

    private async void Interact()
    {
        if (_spatialView is { } spatial)
        {
            if (_client is { State: ClientState.Active } client && !_lobby.Visible)
                spatial.Interact(client, _hud.ShowFeedback);
            return;
        }
        if (_interacting || _leaving || _lobby.Visible || _managedGrant is not { Map: not null } grant)
            return;

        // A retried transfer may already have retired the old UDP seat.
        var pending = _pendingPassage is { } previous && ReferenceEquals(previous.Grant, grant) ? previous.Portal : null;
        BackendLoot? loot = null;
        BackendCollectionNode? collection = null;
        BackendWorldObject? target = null;
        BackendRevivalPoint? beacon = null;
        if (pending is null && InteractionPosition(out var position))
        {
            if (NearbyDungeonReward(position) is { } reward)
            {
                OfferDungeonReward(grant, reward);
                return;
            }
            loot = NearbyLoot(position);
            if (loot is null)
            {
                if (NearbyLootPreview(position) is { } preview)
                {
                    QueueProvisionalPickup(grant, preview);
                    return;
                }
                collection = NearbyCollection(position);
                if (collection is null)
                {
                    target = NearbyWorldObject(position);
                    if (target is null)
                    {
                        beacon = NearbyRevivalPoint(grant, position);
                        if (beacon is null)
                            pending = NearbyPortal(position)?.Key;
                    }
                }
            }
        }
        if (loot is null && pending is null && target is null && collection is null && beacon is null)
            return;
        if (loot is not null)
        {
            await CollectLootAsync(grant, loot);
            return;
        }
        if (collection is not null)
        {
            await ClaimCollectionAsync(grant, collection);
            return;
        }

        _interacting = true;
        try
        {
            if (target is not null)
            {
                await ActivateWorldObjectAsync(grant, target);
                return;
            }
            if (beacon is not null)
            {
                await _lobby.ActivateRevivalPointAsync(grant, beacon.Key);
                if (!_exiting && ReferenceEquals(grant, _managedGrant))
                    _hud.ShowFeedback("已记录重生信标");
                return;
            }
            await TraverseAsync(grant, pending!);
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (_exiting)
                return;
            if (error is BackendException { Code: "world_owner_offline" } &&
                TryRecoverPersonalWorld(automatic: true, ownerOffline: true))
                return;
            var text = BackendLobby.Describe(error);
            if (error is BackendException { Code: "portal_reentry_required" } && _client?.State is not ClientState.Active)
            {
                _traversing = false;
                if (!TryRecoverPersonalWorld(automatic: true))
                    Leave(text);
                return;
            }
            if (_client?.State is ClientState.Disconnected or ClientState.Failed)
                _hud.ShowConnection(text, false, _pendingPassage is not null || CanResume());
            else
                _hud.ShowFeedback(text);
        }
        finally
        {
            _explorationPollDue = 0;
            _interacting = false;
            _traversing = false;
        }
    }

    private async Task ActivateWorldObjectAsync(BackendGrant grant, BackendWorldObject target)
    {
        if (_pendingWorldObject is not { } request || !ReferenceEquals(request.Grant, grant) || request.Key != target.Key)
            _pendingWorldObject = request = (grant, target.Key, Guid.NewGuid().ToString("N"));
        try
        {
            await _lobby.ActivateWorldObjectAsync(grant, target.Key, request.Request);
            _pendingWorldObject = null;
            if (!_exiting && ReferenceEquals(grant, _managedGrant))
                _hud.ShowFeedback($"已启动{target.Name}");
        }
        catch (BackendException error) when (!RetryPassage(error))
        {
            _pendingWorldObject = null;
            throw;
        }
    }

    private async Task TraverseAsync(BackendGrant grant, string key)
    {
        _traversing = true;
        if (_pendingPassage is not { } passage || !ReferenceEquals(passage.Grant, grant) || passage.Portal != key)
            _pendingPassage = passage = (grant, key, Guid.NewGuid().ToString("N"));
        BackendGrant destination;
        try
        {
            try
            {
                destination = await _lobby.TraverseAsync(grant, key, passage.Request);
            }
            catch (Exception error) when (!_exiting && RetryPassage(error))
            {
                destination = await _lobby.TraverseAsync(grant, key, passage.Request);
            }
        }
        catch (BackendException error) when (!RetryPassage(error))
        {
            _pendingPassage = null;
            throw;
        }
        _pendingPassage = null;
        if (!_exiting && ReferenceEquals(grant, _managedGrant))
            JoinManaged(destination, _managedCharacterName);
    }

    private static bool RetryPassage(Exception error) => error is HttpRequestException or TaskCanceledException ||
        error is BackendException backend && (int)backend.Status >= 500;
}
