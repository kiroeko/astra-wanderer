using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private LocalMelee? _localMelee;

    private void StartLocalMelee(ulong sequence, uint target, ArenaFighter fighter, ActorState state, uint tickRate)
    {
        ClearLocalMelee(cancel: false);
        var windup = Math.Max(1, state.AttackWindupTicks);
        var seconds = (double)windup / Math.Max(1, tickRate);
        _localMelee = new(sequence, target, state.AttackWindupTicks, seconds);
        _player.PredictWindupAt(sequence, fighter.Position);
    }

    private void AdvanceLocalCombat(GameClient client, double elapsed)
    {
        _player.SyncBuffPreview(client.LatestTick);
        if (_localMelee is not { } swing)
            return;
        swing.Elapsed += elapsed;
        if (swing.Elapsed >= swing.WindupSeconds + 2)
        {
            if (!swing.FeedbackExpired)
            {
                swing.FeedbackExpired = true;
                ClearLocalMeleeFeedback(swing, cancel: true);
            }
            return;
        }
        if (swing.Released || swing.Elapsed < swing.WindupSeconds)
            return;
        if (!client.TryRenderLocal(out var actor) || actor.State.Health <= 0 || Fighter(swing.Target) is not { } fighter)
        {
            ClearLocalMelee(cancel: true);
            return;
        }
        ReleaseLocalMelee(swing, fighter, predicted: true);
        var from = SampleWorldPosition(actor);
        if (!client.TryRenderRemote(swing.Target, out var target))
            return;
        var to = SampleWorldPosition(target);
        if (!CombatPreview.TryMeleeImpact(actor.State, from, target.State, to, out var impact))
            return;
        if (IsExpedition && (client.MapCollision is not { } collision ||
            !collision.TryReadSegment(from, to, out var blockers) || CombatPreview.TerrainFraction(from, to, blockers) < 1))
            return;
        fighter.PreviewImpact(swing.Sequence, impact);
        if (impact.Fatal)
            PreviewGuardLoot(swing.Sequence, swing.Target, to);
    }

    private void ConfirmLocalMelee(ulong sequence, ulong start, Vector2? target = null)
    {
        if (_localMelee is not { } swing || swing.Sequence != sequence)
            return;
        swing.AuthorityImpact = start + swing.WindupTicks;
        if (target is { } position && !swing.Released)
            _player.AdjustPredictedWindup(sequence, position);
    }

    private bool ResolveLocalMelee(WorldNotice notice)
    {
        if (_localMelee is not { } swing || swing.Target != notice.Target || swing.AuthorityImpact != notice.Tick)
            return false;
        if (_combatTrace is { } trace && _client is { } client)
            trace.Record(new(client.TraceRoom, client.ActorId, swing.Sequence), "impact_authority_received", ArenaCombatTrace.Now(),
                notice.Tick, target: swing.Target);
        if (Fighter(notice.Target) is { } fighter)
        {
            if (!swing.Released)
                ReleaseLocalMelee(swing, fighter, predicted: false);
            fighter.ClearImpactPreview(swing.Sequence);
            if (notice.Kind == (uint)ArenaEvent.Hit)
                fighter.ShowDamage(notice.Value);
        }
        ResolveGuardLootPrediction(swing.Sequence, notice.Tick);
        ClearLocalMelee(cancel: false);
        return true;
    }

    private void ReleaseLocalMelee(LocalMelee swing, ArenaFighter fighter, bool predicted)
    {
        swing.Released = true;
        _player.PredictStrikeAt(swing.Sequence, fighter.Position);
        if (_combatTrace is { } trace && _client is { } client)
            trace.Record(new(client.TraceRoom, client.ActorId, swing.Sequence), "strike_presented", ArenaCombatTrace.Now(),
                client.LatestTick, target: swing.Target, source: predicted ? "prediction" : "authority");
    }

    private void ClearLocalMelee(bool cancel)
    {
        if (_localMelee is not { } swing)
            return;
        _localMelee = null;
        ClearLocalMeleeFeedback(swing, cancel);
    }

    private void ClearLocalMeleeFeedback(LocalMelee swing, bool cancel)
    {
        if (_client is not null)
            Fighter(swing.Target)?.ClearImpactPreview(swing.Sequence);
        if (cancel)
        {
            _player.CancelPredictedSwing(swing.Sequence);
            CancelGuardLootPrediction(swing.Sequence);
        }
    }

    private static Position SampleWorldPosition(RenderActor actor) =>
        new((int)Math.Round(actor.X), (int)Math.Round(actor.Z));

    private sealed class LocalMelee(ulong sequence, uint target, uint windupTicks, double windupSeconds)
    {
        public ulong Sequence { get; } = sequence;
        public uint Target { get; } = target;
        public uint WindupTicks { get; } = windupTicks;
        public double WindupSeconds { get; } = windupSeconds;
        public double Elapsed { get; set; }
        public ulong? AuthorityImpact { get; set; }
        public bool Released { get; set; }
        public bool FeedbackExpired { get; set; }
    }
}
