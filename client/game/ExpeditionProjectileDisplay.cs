using Astra.Network;
using Godot;

namespace Astra.Game;

internal partial class ExpeditionProjectileDisplay : Node2D
{
    private static readonly Color Shaft = new("#ffd481");
    private static readonly Color Edge = new("#4e2e24");
    private readonly Dictionary<ulong, ExpeditionProjectile> _flights = [];
    private readonly HashSet<ulong> _visible = [];
    private readonly List<ulong> _departed = [];
    private readonly List<(ExpeditionProjectileTrace Trace, double Seconds)> _trails = [];
    private double _renderTick;
    private ulong _recordsTick = ulong.MaxValue;
    private Vector2 _releaseOrigin, _releaseDirection;
    private double _releaseRemaining;

    internal void Clear()
    {
        var previouslyVisible = HasDisplay;
        _flights.Clear();
        _trails.Clear();
        _releaseRemaining = 0;
        _recordsTick = ulong.MaxValue;
        if (previouslyVisible)
            QueueRedraw();
    }

    internal void Present(GameClient client, double elapsed)
    {
        var previouslyVisible = HasDisplay;
        _releaseRemaining = Math.Max(0, _releaseRemaining - elapsed);
        _renderTick = client.RemoteRenderTick;
        if (_recordsTick != client.RecordsTick && client.RecordsReady)
            ReadFlightAnchors(client);
        for (var i = _trails.Count - 1; i >= 0; i--)
        {
            var (trace, remaining) = _trails[i];
            if (remaining <= elapsed)
                _trails.RemoveAt(i);
            else
                _trails[i] = (trace, remaining - elapsed);
        }
        foreach (var notice in client.PresentationEvents)
        {
            if (notice.TryReadProjectileTrace(out var trace))
                _trails.Add((trace, 0.16));
        }
        if (previouslyVisible || HasDisplay)
            QueueRedraw();
    }

    internal void ShowLocalRelease(Vector2 origin, Vector2 direction)
    {
        _releaseOrigin = origin;
        _releaseDirection = direction;
        _releaseRemaining = 0.10;
        QueueRedraw();
    }

    internal void CancelLocalRelease()
    {
        if (_releaseRemaining > 0)
        {
            _releaseRemaining = 0;
            QueueRedraw();
        }
    }

    private bool HasDisplay => _flights.Count > 0 || _trails.Count > 0 || _releaseRemaining > 0;

    private void ReadFlightAnchors(GameClient client)
    {
        _recordsTick = client.RecordsTick;
        _visible.Clear();
        _departed.Clear();
        foreach (var (key, bytes) in client.Records)
        {
            if (!ExplorationProjectiles.TryReadProjectile(key, bytes.Span, out var projectile))
                continue;
            _visible.Add(projectile.Id);
            // The velocity is constant. Keep the first anchor while visible
            // so a fresh cell record cannot jump ahead of the render clock.
            _flights.TryAdd(projectile.Id, projectile);
        }
        foreach (var id in _flights.Keys)
            if (!_visible.Contains(id))
                _departed.Add(id);
        foreach (var id in _departed)
            _flights.Remove(id);
    }

    public override void _Draw()
    {
        if (_releaseRemaining > 0)
            DrawArc(_releaseOrigin + _releaseDirection * 16, 9, _releaseDirection.Angle() - 0.65f,
                _releaseDirection.Angle() + 0.65f, 12, WithAlpha(Shaft, (float)(_releaseRemaining / 0.10)), 2, true);
        foreach (var flight in _flights.Values)
        {
            if (_renderTick < flight.AnchorTick || _renderTick >= flight.ExpiresAtTick)
                continue;
            var (x, z) = flight.SampleAt(_renderTick);
            var tip = ArenaClient.Project(x, z);
            var heading = ArenaClient.Project(flight.Step.X, flight.Step.Z).Normalized();
            DrawShaft(tip - heading * 24, tip, 1);
        }
        foreach (var (trace, remaining) in _trails)
        {
            var from = ArenaClient.Project(trace.From.X, trace.From.Z);
            var to = ArenaClient.Project(trace.To.X, trace.To.Z);
            var alpha = (float)(remaining / 0.16);
            DrawShaft(from, to, alpha);
            if (trace.Stop is ProjectileStop.Hit or ProjectileStop.Blocked)
                DrawArc(to, 4 + (1 - alpha) * 7, 0, MathF.Tau, 16, WithAlpha(Shaft, alpha), 2, true);
        }
    }

    private void DrawShaft(Vector2 from, Vector2 tip, float alpha)
    {
        DrawLine(from, tip, WithAlpha(Edge, alpha), 5, true);
        DrawLine(from, tip, WithAlpha(Shaft, alpha), 2, true);
        DrawCircle(tip, 2.4f, WithAlpha(Shaft, alpha), antialiased: true);
    }

    private static Color WithAlpha(Color color, float alpha) => new(color.R, color.G, color.B, alpha);
}
