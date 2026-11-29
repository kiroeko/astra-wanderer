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
    private readonly Dictionary<ulong, LocalFlight> _previews = [];
    private readonly Dictionary<ulong, Vector2> _flightOffsets = [];
    private readonly List<ulong> _finishedPreviews = [];
    private double _renderTick;
    private double _localRenderTick;
    private uint _localActor;
    private readonly HashSet<ulong> _endedLocalFlights = [];
    private readonly Queue<ulong> _endedOrder = [];
    private ulong _recordsTick = ulong.MaxValue;
    private Vector2 _releaseOrigin, _releaseDirection;
    private ulong _releaseSequence;
    private double _releaseRemaining;
    private (Vector2 Origin, Vector2 Direction, float Progress)? _charge;

    internal void Clear()
    {
        var previouslyVisible = HasDisplay;
        _flights.Clear();
        _trails.Clear();
        _releaseRemaining = 0;
        _previews.Clear();
        _flightOffsets.Clear();
        _charge = null;
        _endedLocalFlights.Clear();
        _endedOrder.Clear();
        _recordsTick = ulong.MaxValue;
        if (previouslyVisible)
            QueueRedraw();
    }

    internal void Present(GameClient client, double elapsed, uint firstGuard, Action<ulong, BowImpactPreview> predictImpact)
    {
        var previouslyVisible = HasDisplay;
        _releaseRemaining = Math.Max(0, _releaseRemaining - elapsed);
        _renderTick = client.RemoteRenderTick;
        _localActor = client.ActorId;
        _localRenderTick = client.PredictedTick;
        var correction = Mathf.Exp(-(float)elapsed / 0.055f);
        foreach (var id in _flightOffsets.Keys)
            _flightOffsets[id] *= correction;
        foreach (var notice in client.Events)
        {
            if (!notice.TryReadProjectileResult(out var outcome))
                continue;
            if (_endedLocalFlights.Add(outcome.Id))
                _endedOrder.Enqueue(outcome.Id);
            if (_endedOrder.Count > 32)
                _endedLocalFlights.Remove(_endedOrder.Dequeue());
            _flights.Remove(outcome.Id);
            _flightOffsets.Remove(outcome.Id);
            if (notice.Origin is { } origin)
                _previews.Remove(origin.Sequence);
        }
        if (_recordsTick != client.RecordsTick && client.RecordsReady)
            ReadFlightAnchors(client);
        _finishedPreviews.Clear();
        foreach (var (sequence, preview) in _previews)
        {
            preview.Elapsed += elapsed;
            if (preview.Elapsed >= preview.DisplaySeconds)
                _finishedPreviews.Add(sequence);
            else if (AdvancePreview(preview, client, firstGuard) is { } impact)
                predictImpact(sequence, impact);
        }
        foreach (var sequence in _finishedPreviews)
            _previews.Remove(sequence);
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

    internal void ShowLocalCharge(Position start, Position step, float progress)
    {
        _charge = (ArenaClient.Project(start.X, start.Z), ArenaClient.Project(step.X, step.Z).Normalized(), progress);
        QueueRedraw();
    }

    internal void ClearLocalCharge()
    {
        if (_charge is null)
            return;
        _charge = null;
        QueueRedraw();
    }

    internal void ShowLocalRelease(ulong sequence, Position start, Position step, double lifetimeSeconds, int damage)
    {
        if (HasAuthoritativeRelease(sequence))
            return;
        _releaseSequence = sequence;
        _releaseOrigin = ArenaClient.Project(start.X, start.Z);
        _releaseDirection = ArenaClient.Project(step.X, step.Z).Normalized();
        _releaseRemaining = 0.10;
        _previews.Add(sequence, new(start, step, lifetimeSeconds, damage));
        QueueRedraw();
    }

    internal bool HasAuthoritativeRelease(ulong sequence) =>
        _flights.Values.Any(projectile => projectile.MatchesLocalShot(_localActor, sequence));

    internal void CancelLocalRelease(ulong sequence)
    {
        var previewRemoved = _previews.Remove(sequence);
        if (_releaseSequence == sequence)
        {
            _releaseRemaining = 0;
            previewRemoved = true;
        }
        if (previewRemoved)
            QueueRedraw();
    }

    private bool HasDisplay => _flights.Count > 0 || _trails.Count > 0 || _previews.Count > 0 || _releaseRemaining > 0 || _charge is not null;

    private static BowImpactPreview? AdvancePreview(LocalFlight preview, GameClient client, uint firstGuard)
    {
        if (preview.Stopped || client.MapCollision is not { } collision)
            return null;
        var ticks = Math.Min(preview.Elapsed, preview.PredictionSeconds) * client.TickRate;
        var next = new Position(preview.Start.X + (int)Math.Round(preview.Step.X * ticks),
            preview.Start.Z + (int)Math.Round(preview.Step.Z * ticks));
        if (preview.Point == next || !collision.TryReadSegment(preview.Point, next, out var blockers))
            return null;
        var fraction = CombatPreview.TerrainFraction(preview.Point, next, blockers);
        var hitsGuard = CombatPreview.TryBowImpact(preview.Point, next, client.LatestActors, firstGuard, fraction, preview.Damage,
            out var localImpact);
        if (hitsGuard)
            fraction = localImpact.Fraction;
        preview.Stopped = fraction < 1;
        preview.Point = new(preview.Point.X + (int)Math.Round(((long)next.X - preview.Point.X) * fraction),
            preview.Point.Z + (int)Math.Round(((long)next.Z - preview.Point.Z) * fraction));
        return hitsGuard ? localImpact : null;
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
            if (projectile.Owner == _localActor && _previews.Remove(projectile.ShotSequence, out var preview))
            {
                var (x, z) = projectile.SampleAt(_localRenderTick);
                _flightOffsets[projectile.Id] = ArenaClient.Project(preview.Point.X, preview.Point.Z) - ArenaClient.Project(x, z);
            }
            // The velocity is constant. Keep the first anchor while visible
            // so a fresh cell record cannot jump ahead of the render clock.
            _flights.TryAdd(projectile.Id, projectile);
        }
        foreach (var id in _flights.Keys)
            if (!_visible.Contains(id))
                _departed.Add(id);
        foreach (var id in _departed)
        {
            _flights.Remove(id);
            _flightOffsets.Remove(id);
        }
    }

    public override void _Draw()
    {
        if (_charge is { } charge)
        {
            var origin = charge.Origin + charge.Direction * 14;
            var angle = charge.Direction.Angle();
            DrawArc(origin, 12, angle - 0.85f, angle + 0.85f, 16, WithAlpha(Shaft, 0.30f), 2, true);
            if (charge.Progress > 0)
                DrawArc(origin, 12, angle - 0.85f, angle - 0.85f + 1.7f * charge.Progress, 16, Shaft, 3, true);
        }
        if (_releaseRemaining > 0)
            DrawArc(_releaseOrigin + _releaseDirection * 16, 9, _releaseDirection.Angle() - 0.65f,
                _releaseDirection.Angle() + 0.65f, 12, WithAlpha(Shaft, (float)(_releaseRemaining / 0.10)), 2, true);
        foreach (var preview in _previews.Values)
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
            tip += _flightOffsets.GetValueOrDefault(flight.Id);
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

    private sealed class LocalFlight(Position start, Position step, double lifetimeSeconds, int damage)
    {
        public Position Start { get; } = start;
        public Position Step { get; } = step;
        public Position Point { get; set; } = start;
        public bool Stopped { get; set; }
        public double Elapsed { get; set; }
        public int Damage { get; } = damage;
        public double PredictionSeconds { get; } = Math.Min(lifetimeSeconds, 0.22);
        public double DisplaySeconds { get; } = Math.Min(lifetimeSeconds, 0.42);
    }
}
