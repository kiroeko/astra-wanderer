using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private SpatialExpeditionView? _spatialView;

    private void ResetSpatialView(BackendMap? map)
    {
        _spatialView?.Stop();
        _spatialView = null;
        var spatial = map?.Spatial;
        _ground.Visible = spatial is null;
        GetNode<Node2D>("Fighters").Visible = spatial is null;
        _camera.Enabled = spatial is null;
        if (spatial is null || map is null)
            return;

        _spatialView = new SpatialExpeditionView { Name = "SpatialExploration" };
        _spatialView.Setup(spatial, stop => _lobby.FetchSceneIndexAsync(map, stop));
        AddChild(_spatialView);
    }

    private void UpdateSpatialRoom(SpatialExpeditionView spatial, bool gameInput, double delta)
    {
        var client = _client!;
        var movement = gameInput ? Input.GetVector("arena_left", "arena_right", "arena_up", "arena_down") : Vector2.Zero;
        var correction = spatial.UpdateRoom(client, gameInput, movement, delta, _hud.ShowFeedback);
        if (correction is { } pose && _managedGrant is { Map: not null } grant)
            _lobby.CachePoseCorrection(grant, client.Epoch, client.ActorId, pose);
        HandleConnectionState();
        if (ReferenceEquals(client, _client) && client.TryAuthoritativeActor(client.ActorId, out var local))
        {
            if (InDungeon && spatial.EntrySceneReady)
                client.TryReportSceneReady();
            _hud.UpdatePlayer(local);
            _hud.SetMeleeEnabled(local.AttackReadyTick <= client.LatestTick);
            var players = 0;
            foreach (var actor in client.LatestActors)
            {
                if (actor.Id < DummyId)
                    players++;
            }
            _hud.UpdateRoomStatus(client.RoundTripMilliseconds, players);
            if (gameInput && Input.IsActionJustPressed("spatial_attack"))
                spatial.Attack(client);
            if (gameInput && Input.IsActionJustPressed("spatial_interact"))
                spatial.Interact(client, _hud.ShowFeedback);
        }
        _hud.TickFeedback(delta);
    }
}
