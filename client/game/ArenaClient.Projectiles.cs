using Astra.Network;
using Astra.Network.Wire;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    internal const uint OrdinaryBowAction = 8;
    internal const uint ChargedBowAction = 9;

    private ProjectileDisplay _bowDisplay = null!;
    private Vector2 _bowFacing = Vector2.Right;
    private readonly Dictionary<uint, LocalProjectileSkill> _localProjectileSkills = [];
    private readonly Dictionary<ulong, uint> _projectileImpacts = [];
    private Dictionary<uint, BackendProjectileSkill>? AuthoredProjectileSkills => _managedGrant?.Map?.RangedSkills;

    private static ulong ActionBufferTicks(GameClient client) => (ulong)client.TickRate * 150 / 1_000;

    private void InitializeExpeditionBow()
    {
        _bowDisplay = new ProjectileDisplay { Name = "Projectiles", ZIndex = 1 };
        AddChild(_bowDisplay);
        _hud.ProjectileRequested += action => QueueExpeditionProjectile(action, aimAtMouse: false);
    }

    private void ResetExpeditionBow()
    {
        ClearBowPresentation();
        _localProjectileSkills.Clear();
        _hud.ClearProjectileButtons();
        _bowFacing = Vector2.Right;
    }

    private void ClearBowPresentation()
    {
        foreach (var use in _localProjectileSkills.Values)
            use.Launch = null;
        foreach (var sequence in _projectileImpacts.Keys.ToArray())
            ClearProjectileImpact(sequence, cancel: true);
        _bowDisplay.Clear();
    }

    private static ulong ProjectileReadyTick(GameClient client, ProjectileSkillState state, BackendProjectileSkill skill,
        LocalProjectileSkill? use)
    {
        var afterRelease = state.ReleaseTick == 0 ? 0 : state.ReleaseTick + skill.CooldownTicks(client.TickRate);
        return Math.Max(Math.Max(state.ReadyTick, afterRelease), use?.Cooldown.ReadyTick ?? 0);
    }

    private bool CanQueueProjectile(GameClient client, ActorState actor, LocalProjectileSkill? use, ulong readyTick) =>
        actor.Health > 0 && _roundRevision.HasValue && use?.Launch is null &&
        CanSendBufferedAction(client, readyTick);

    // The prediction clock can lead the host. Use the last authoritative step
    // when deciding whether an action fits in the host's acceptance window.
    private static bool CanSendBufferedAction(GameClient client, ulong readyTick) =>
        readyTick <= client.LatestTick + ActionBufferTicks(client);

    private void QueueExpeditionProjectile(uint action, bool aimAtMouse)
    {
        if (!IsExpedition || _lobby.Visible || _traversing || _client is not { State: ClientState.Active } client ||
            _roundRevision is not { } revision || !client.TryRenderLocal(out var actor) ||
            AuthoredProjectileSkills is not { } authored || !authored.TryGetValue(action, out var skill) ||
            !actor.State.TryGetProjectileSkill(action, out var state))
            return;
        var use = _localProjectileSkills.GetValueOrDefault(action);
        var readyTick = ProjectileReadyTick(client, state, skill, use);
        if (!CanQueueProjectile(client, actor.State, use, readyTick))
            return;

        var direction = _bowFacing;
        var destination = aimAtMouse ? GetGlobalMousePosition() : Fighter(_expeditionTarget)?.GlobalPosition;
        if (destination is { } point)
        {
            var offset = point - _player.GlobalPosition;
            if (offset.LengthSquared() > 1)
                direction = new Vector2(offset.X, offset.Y / GroundDepth).Normalized();
        }
        var aim = new Position(Mathf.RoundToInt(direction.X * 10_000), Mathf.RoundToInt(direction.Y * 10_000));
        if (!ProjectileTrajectories.TryLinearStep(skill.Speed, client.TickRate, aim, out var step) ||
            !client.TryQueueProjectile(action, revision, aim, out var sequence))
            return;

        _bowFacing = direction;
        var start = Math.Max(client.NextActionTick, readyTick);
        var charge = skill.ChargeTicks(client.TickRate);
        var lifetime = (double)skill.LifetimeTicks(client.TickRate) / client.TickRate;
        var damage = Math.Min(1_000_000, skill.Damage + actor.State.RangedDamageBonus);
        if (use is null)
            _localProjectileSkills.Add(action, use = new());
        use.Cooldown.Start(sequence, start, charge + skill.CooldownTicks(client.TickRate));
        use.LastSequence = sequence;
        use.Launch = new(sequence, start, charge, step, lifetime, damage);
        _pending.Add(sequence, (ArenaAction)action);
        AdvanceProjectileLaunch(use, actor, client.NextActionTick);
    }

    private bool ApplyProjectileReceipt(ActionReceipt receipt, GameClient client, uint action)
    {
        if (AuthoredProjectileSkills is not { } authored || !authored.TryGetValue(action, out var skill) ||
            !_localProjectileSkills.TryGetValue(action, out var use))
            return false;

        use.Cooldown.Resolve(receipt, skill.ChargeTicks(client.TickRate) + skill.CooldownTicks(client.TickRate));
        if (receipt.Code == ResultCode.Applied)
        {
            if (use.Launch?.Sequence == receipt.Sequence)
            {
                if (use.Launch.ChargeTicks > 0)
                    use.Launch.StartTick = receipt.Tick;
                else
                    use.Launch = null; // The authority launched the shot before the local start estimate.
            }
        }
        else
        {
            if (use.Launch?.Sequence == receipt.Sequence)
                use.Launch = null;
            _bowDisplay.CancelLocalRelease(receipt.Sequence);
            ClearProjectileImpact(receipt.Sequence, cancel: true);
            if (receipt.Code is ResultCode.Expired or ResultCode.Rejected)
                _hud.ShowFeedback("投射物未能发射");
        }
        return true;
    }

    private void UpdateExpeditionBow(GameClient client, Vector2 movement, double elapsed)
    {
        if (!IsExpedition)
            return;
        if (movement.LengthSquared() > 0)
            _bowFacing = movement.Normalized();
        foreach (var notice in client.Events)
        {
            if (notice.TryReadProjectileCancellation(out var command) && command.ActorId == client.ActorId)
            {
                foreach (var use in _localProjectileSkills.Values)
                {
                    if (use.Launch?.Sequence == command.Sequence)
                        use.Launch = null;
                    if (use.LastSequence == command.Sequence)
                        use.Cooldown.Reset();
                }
                _bowDisplay.CancelLocalRelease(command.Sequence);
                ClearProjectileImpact(command.Sequence, cancel: true);
                _hud.ShowFeedback("蓄力中断");
                continue;
            }
            if (!notice.TryReadProjectileResult(out var result))
                continue;
            if (notice.Origin is { } origin)
            {
                foreach (var use in _localProjectileSkills.Values)
                    if (use.Launch?.Sequence == origin.Sequence)
                        use.Launch = null;
                if (_projectileImpacts.TryGetValue(origin.Sequence, out var target))
                {
                    var matched = result.Stop == ProjectileStop.Hit && result.Target == target;
                    if (matched)
                        ResolveGuardLootPrediction(origin.Sequence, notice.Tick);
                    ClearProjectileImpact(origin.Sequence, cancel: !matched);
                }
            }
            if (result.Stop == ProjectileStop.Hit)
                _hud.ShowFeedback("投射物命中");
            else if (result.Stop == ProjectileStop.Blocked)
                _hud.ShowFeedback("投射物被挡住");
        }
        _bowDisplay.Present(client, elapsed, SweepProjectile);
        if (!client.TryRenderLocal(out var local))
            return;
        _bowDisplay.ClearLocalCharge();
        foreach (var use in _localProjectileSkills.Values)
            AdvanceProjectileLaunch(use, local, client.NextActionTick);
        if (AuthoredProjectileSkills is not { } authored)
            return;
        _hud.BeginProjectileButtons();
        foreach (var state in local.State.ProjectileSkills.Span)
        {
            if (!authored.TryGetValue(state.Action, out var skill))
                continue;
            var use = _localProjectileSkills.GetValueOrDefault(state.Action);
            var readyTick = ProjectileReadyTick(client, state, skill, use);
            var charging = local.State.Health > 0 && (use?.Launch is { ChargeTicks: > 0 } localLaunch &&
                localLaunch.StartTick <= client.NextActionTick || state.ReleaseTick > client.PredictedTick &&
                !_bowDisplay.HasAuthoritativeRelease(use?.LastSequence ?? 0));
            _hud.SetProjectileButton(state.Action, skill.Key, CanQueueProjectile(client, local.State, use, readyTick), charging);
        }
        _hud.EndProjectileButtons();
    }

    private void AdvanceProjectileLaunch(LocalProjectileSkill use, RenderActor actor, ulong tick)
    {
        if (use.Launch is not { } launch)
            return;
        if (actor.State.Health <= 0 || _bowDisplay.HasAuthoritativeRelease(launch.Sequence))
        {
            use.Launch = null;
            return;
        }
        if (tick < launch.StartTick)
            return;
        var position = SampleWorldPosition(actor);
        var elapsed = tick - launch.StartTick;
        if (elapsed < launch.ChargeTicks)
            _bowDisplay.ShowLocalCharge(position, launch.Step, (float)elapsed / launch.ChargeTicks);
        else
        {
            use.Launch = null;
            _bowDisplay.ShowLocalRelease(launch.Sequence, position, launch.Step, launch.Lifetime, launch.Damage);
        }
    }

    private double? SweepProjectile(ulong sequence, Position from, Position to, int damage)
    {
        if (_client?.MapCollision is not { } collision || !collision.TryReadSegment(from, to, out var blockers))
            return null;
        var wall = CombatPreview.TerrainFraction(from, to, blockers);
        if (!CombatPreview.TryProjectileImpact(from, to, _client.LatestActors, DummyId, wall, damage, out var impact))
            return wall;
        _projectileImpacts[sequence] = impact.Target;
        Fighter(impact.Target)?.PreviewImpact(sequence, impact.Impact);
        if (impact.Impact.Fatal)
            PreviewGuardLoot(sequence, impact.Target, impact.Position);
        return impact.Fraction;
    }

    private void ClearProjectileImpact(ulong sequence, bool cancel)
    {
        if (!_projectileImpacts.Remove(sequence, out var target))
            return;
        Fighter(target)?.ClearImpactPreview(sequence);
        if (cancel)
            CancelGuardLootPrediction(sequence);
    }

    private sealed class LocalProjectileSkill
    {
        public ProjectileCooldown Cooldown { get; } = new();
        public ProjectileLaunch? Launch { get; set; }
        public ulong LastSequence { get; set; }
    }

    private sealed class ProjectileLaunch(ulong sequence, ulong startTick, ulong chargeTicks, Position step,
        double lifetime, int damage)
    {
        public ulong Sequence { get; } = sequence;
        public ulong StartTick { get; set; } = startTick;
        public ulong ChargeTicks { get; } = chargeTicks;
        public Position Step { get; } = step;
        public double Lifetime { get; } = lifetime;
        public int Damage { get; } = damage;
    }
}
