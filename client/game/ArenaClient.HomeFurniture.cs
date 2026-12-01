using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private const int FurnitureDistance = 1800;
    private BackendHomeDecorations? _homeDecorations;
    private string? _furnitureToPlace;
    private bool _changingFurniture;
    private Position? _pendingFurniturePosition;

    private void ResetHomeFurniture()
    {
        _homeDecorations = null;
        _furnitureToPlace = null;
        _pendingFurniturePosition = null;
        _ground.SetFurniture([]);
        _ground.SetFurniturePreview(null);
        _hud.SetHomeFurnitureActions(null, false, false, false, false, false);
    }

    private void ToggleFurniturePlacement(string item)
    {
        if (_furnitureToPlace is not null)
        {
            _furnitureToPlace = null;
            return;
        }
        if (_changingFurniture || _lobby.Visible || _homeDecorations?.CanEdit != true || !InteractionPosition(out _))
            return;
        _furnitureToPlace = item;
        _hud.ShowFeedback("左键确认位置，右键取消");
    }

    private void UpdateFurniturePlacement(BackendGrant grant)
    {
        var active = grant.Map?.Home == true && !_lobby.Visible && InteractionPosition(out _);
        var canEdit = active && _homeDecorations?.CanEdit == true;
        if (!canEdit)
            _furnitureToPlace = null;
        var hasFurniture = active && _homeDecorations?.Furniture.Any(furniture => furniture.Reclaimable) == true;
        _hud.SetHomeFurnitureActions(grant.Map?.FurnitureItems, canEdit, hasFurniture, hasFurniture && NearbyFurniture() is not null,
            _furnitureToPlace is not null, _changingFurniture);
        Position? preview = _pendingFurniturePosition;
        if (_furnitureToPlace is not null && TryFurnitureDestination(_ground.GetLocalMousePosition(), out var position, out _))
            preview = position;
        _ground.SetFurniturePreview(preview);
    }

    private BackendFurniture? NearbyFurniture()
    {
        if (!InteractionPosition(out var origin))
            return null;
        return _homeDecorations?.Furniture.Where(item => item.Reclaimable &&
            DistanceSquared(item.Position, origin) <= FurnitureDistance * FurnitureDistance && CanReachInteraction(origin, item.Position))
            .MinBy(item => DistanceSquared(item.Position, origin));
    }

    private bool TryFurnitureDestination(Vector2 mouse, out Position position, out int heading)
    {
        position = default;
        heading = 0;
        if (!InteractionPosition(out var origin))
            return false;
        position = new Position(Mathf.RoundToInt(mouse.X * 1000 / TilePixels), Mathf.RoundToInt(mouse.Y * 1000 / (TilePixels * GroundDepth)));
        if (DistanceSquared(position, origin) > FurnitureDistance * FurnitureDistance || !CanReachInteraction(origin, position))
            return false;
        var angle = Mathf.Atan2(position.Z - origin.Z, position.X - origin.X);
        heading = (Mathf.RoundToInt(Mathf.RadToDeg(angle)) + 360) % 360;
        return true;
    }

    public override void _UnhandledInput(InputEvent @event)
    {
        if (_furnitureToPlace is not { } item || _changingFurniture || _lobby.Visible ||
            _managedGrant is not { Map.Home: true } grant || @event is not InputEventMouseButton { Pressed: true } mouse)
            return;
        if (mouse.ButtonIndex == MouseButton.Right)
        {
            _furnitureToPlace = null;
            GetViewport().SetInputAsHandled();
            return;
        }
        if (mouse.ButtonIndex != MouseButton.Left)
            return;
        GetViewport().SetInputAsHandled();
        var point = _ground.GetGlobalTransformWithCanvas().AffineInverse() * mouse.Position;
        if (!TryFurnitureDestination(point, out var position, out var heading))
        {
            _hud.ShowFeedback("家具要摆在附近可到达的地面");
            return;
        }
        _furnitureToPlace = null;
        _pendingFurniturePosition = position;
        var request = Guid.NewGuid().ToString("N");
        ChangeFurniture(grant, () => _lobby.PlaceFurnitureAsync(grant, request, item, position, heading), null);
    }

    private void ReclaimNearbyFurniture()
    {
        if (_changingFurniture || _lobby.Visible || _managedGrant is not { Map.Home: true } grant || NearbyFurniture() is not { } item)
            return;
        _furnitureToPlace = null;
        var request = Guid.NewGuid().ToString("N");
        ChangeFurniture(grant, () => _lobby.ReclaimFurnitureAsync(grant, request, item.Id), item);
    }

    private async void ChangeFurniture(BackendGrant grant, Func<Task<BackendFurnitureReceipt>> send, BackendFurniture? reclaim)
    {
        _changingFurniture = true;
        _lootVersion++;
        var generation = _explorationGeneration;
        var pending = reclaim is null ? Guid.Empty : _lobby.BeginItemAcquisition(grant.CharacterId, new BackendItem(reclaim.Item, 1));
        if (reclaim is not null && _homeDecorations is { } before)
            _ground.SetFurniture(Array.FindAll(before.Furniture, item => item.Id != reclaim.Id));
        var confirmed = false;
        _hud.ShowFeedback(reclaim is null ? "摆放中…" : "已收回 · 待确认");
        try
        {
            var result = await send();
            confirmed = true;
            if (IsCurrentExploration(grant, generation))
            {
                _hud.ShowFeedback(reclaim is null ? "家具已摆放" : "家具已放回背包");
                var items = _homeDecorations?.Furniture ?? [];
                if (_homeDecorations is { } home)
                {
                    _homeDecorations = home with
                    {
                        Furniture = reclaim is null
                            ? [..items.Where(item => item.Id != result.Furniture.Id), result.Furniture with { Reclaimable = true }]
                            : items.Where(item => item.Id != result.Furniture.Id).ToArray(),
                    };
                }
            }
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (IsCurrentExploration(grant, generation))
                _hud.ShowFeedback(BackendLobby.Describe(error));
        }
        finally
        {
            _lobby.FinishItemAcquisition(pending, confirmed);
            _changingFurniture = false;
            if (IsCurrentExploration(grant, generation))
            {
                _pendingFurniturePosition = null;
                _ground.SetFurniture(_homeDecorations?.Furniture ?? []);
                _lootVersion++;
                _explorationPollDue = 0;
            }
        }
    }
}

public partial class BackendLobby
{
    internal Task<BackendFurnitureReceipt> PlaceFurnitureAsync(BackendGrant grant, string request, string item, Position position, int heading) =>
        ConfirmItemAcquisitionAsync((backend, stop) =>
            backend.PlaceHomeFurnitureAsync(grant.Room.Id, grant.CharacterId, request, item, position, heading, stop));

    internal Task<BackendFurnitureReceipt> ReclaimFurnitureAsync(BackendGrant grant, string request, string item) =>
        ConfirmItemAcquisitionAsync((backend, stop) => backend.ReclaimHomeFurnitureAsync(grant.Room.Id, grant.CharacterId, request, item, stop));
}
