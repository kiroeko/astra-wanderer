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
    private double _localRenderTick;
    private uint _localActor;
    private LocalFlight? _preview;
    private ulong _correctingFlight;
    private Vector2 _flightOffset;
    private readonly HashSet<ulong> _endedLocalFlights = [];
    private readonly Queue<ulong> _endedOrder = [];
    private ulong _recordsTick = ulong.MaxValue;
    private Vector2 _releaseOrigin, _releaseDirection;
    private double _releaseRemaining;

    internal void Clear()
    {
        var previouslyVisible = HasDisplay;
        _flights.Clear();
        _trails.Clear();
        _releaseRemaining = 0;
        _preview = null;
        _correctingFlight = 0;
        _flightOffset = Vector2.Zero;
        _endedLocalFlights.Clear();
        _endedOrder.Clear();
        _recordsTick = ulong.MaxValue;
        if (previouslyVisible)
            QueueRedraw();
    }

    internal (ulong Sequence, BowImpactPreview Impact)? Present(GameClient client, double elapsed, uint firstGuard)
    {
        var previouslyVisible = HasDisplay;
        _releaseRemaining = Math.Max(0, _releaseRemaining - elapsed);
        _renderTick = client.RemoteRenderTick;
        _localActor = client.ActorId;
        _localRenderTick = client.PredictedTick;
        _flightOffset *= Mathf.Exp(-(float)elapsed / 0.055f);
        foreach (var notice in client.Events)
        {
            if (!notice.TryReadProjectileResult(out var outcome))
                continue;
            if (_endedLocalFlights.Add(outcome.Id))
                _endedOrder.Enqueue(outcome.Id);
            if (_endedOrder.Count > 32)
                _endedLocalFlights.Remove(_endedOrder.Dequeue());
            _flights.Remove(outcome.Id);
            if (notice.Origin is { } origin && _preview?.Sequence == origin.Sequence)
                _preview = null;
        }
        if (_recordsTick != client.RecordsTick && client.RecordsReady)
            ReadFlightAnchors(client);
        var localImpact = AdvancePreview(client, elapsed, firstGuard);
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
        return localImpact;
    }

    internal void ShowLocalRelease(ulong sequence, Position start, Position step)
    {
        _releaseOrigin = ArenaClient.Project(start.X, start.Z);
        _releaseDirection = ArenaClient.Project(step.X, step.Z).Normalized();
        _releaseRemaining = 0.10;
        _preview = new(sequence, start, step);
        QueueRedraw();
    }

    internal void CancelLocalRelease(ulong sequence)
    {
        if (_preview?.Sequence == sequence)
        {
            _preview = null;
            _releaseRemaining = 0;
            QueueRedraw();
        }
    }

    private bool HasDisplay => _flights.Count > 0 || _trails.Count > 0 || _preview is not null || _releaseRemaining > 0;

    private (ulong Sequence, BowImpactPreview Impact)? AdvancePreview(GameClient client, double elapsed, uint firstGuard)
    {
        if (_preview is not { } preview)
            return null;
        preview.Elapsed += elapsed;
        if (preview.Elapsed > 0.42)
        {
            _preview = null;
            return null;
        }
        if (preview.Stopped || client.MapCollision is not { } collision)
            return null;
        var ticks = Math.Min(preview.Elapsed, 0.22) * client.TickRate;
        var next = new Position(preview.Start.X + (int)Math.Round(preview.Step.X * ticks),
            preview.Start.Z + (int)Math.Round(preview.Step.Z * ticks));
        if (preview.Point == next || !collision.TryReadSegment(preview.Point, next, out var blockers))
            return null;
        var fraction = CombatPreview.TerrainFraction(preview.Point, next, blockers);
        var hitsGuard = CombatPreview.TryBowImpact(preview.Point, next, client.LatestActors, firstGuard, fraction,
            out var localImpact);
        if (hitsGuard)
            fraction = localImpact.Fraction;
        preview.Stopped = fraction < 1;
        preview.Point = new(preview.Point.X + (int)Math.Round(((long)next.X - preview.Point.X) * fraction),
            preview.Point.Z + (int)Math.Round(((long)next.Z - preview.Point.Z) * fraction));
        return hitsGuard ? (preview.Sequence, localImpact) : null;
    }

    private void ReadFlightAnchors(GameClient client)
    {
        _recordsTick = client.RecordsTick;
        _visible.Clear();
        _departed.Clear();
        foreach (var (key, bytes) in client.Records)
        {
            if (!ExplorationProjectiles.TryReadProjectile(key, bytes.Span, out var projectile))
                continue;
            if (projectile.Owner == _localActor && _endedLocalFlights.Contains(projectile.Id))
                continue;
            _visible.Add(projectile.Id);
            if (_preview is { } preview && projectile.MatchesLocalShot(_localActor, preview.Sequence))
            {
                var (x, z) = projectile.SampleAt(_localRenderTick);
                _correctingFlight = projectile.Id;
                _flightOffset = ArenaClient.Project(preview.Point.X, preview.Point.Z) - ArenaClient.Project(x, z);
                _preview = null;
            }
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
        if (_preview is { } preview)
        {
            var tip = ArenaClient.Project(preview.Point.X, preview.Point.Z);
            var heading = ArenaClient.Project(preview.Step.X, preview.Step.Z).Normalized();
            DrawShaft(tip - heading * 24, tip, 0.68f);
        }
        foreach (var flight in _flights.Values)
        {
            var renderTick = flight.Owner == _localActor ? _localRenderTick : _renderTick;
            if (renderTick < flight.AnchorTick || renderTick >= flight.ExpiresAtTick)
                continue;
            var (x, z) = flight.SampleAt(renderTick);
            var tip = ArenaClient.Project(x, z);
            if (_correctingFlight == flight.Id)
                tip += _flightOffset;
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

    private sealed class LocalFlight(ulong sequence, Position start, Position step)
    {
        public ulong Sequence { get; } = sequence;
        public Position Start { get; } = start;
        public Position Step { get; } = step;
        public Position Point { get; set; } = start;
        public bool Stopped { get; set; }
        public double Elapsed { get; set; }
    }
}
