using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private const double ArrivalDuration = 2.6;
    private bool _showingArrival;
    private double _arrivalElapsed;
    private Vector2 _gameZoom;

    private void BeginWorldArrival()
    {
        _gameZoom = _camera.Zoom;
        _arrivalElapsed = 0;
        _showingArrival = true;
    }

    private void UpdateWorldArrival(double delta)
    {
        if (!_showingArrival || _lobby.Visible || _client?.TryRenderLocal(out _) != true)
            return;

        _arrivalElapsed += delta;
        var t = (float)Math.Clamp(_arrivalElapsed / ArrivalDuration, 0, 1);
        var blend = t * t * (3 - 2 * t);
        _camera.Zoom = (_gameZoom * 0.52f).Lerp(_gameZoom, blend);
        _camera.Position += new Vector2(0, -95) * (1 - blend);
        if (_arrivalElapsed < ArrivalDuration)
            return;

        ResetWorldArrival();
        if (_managedGrant is { } grant)
            _ = _lobby.CompleteArrivalAsync(grant);
    }

    private void ResetWorldArrival()
    {
        if (!_showingArrival)
            return;
        _camera.Zoom = _gameZoom;
        _showingArrival = false;
    }
}
