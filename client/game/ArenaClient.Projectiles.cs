using Astra.Network;
using Astra.Network.Wire;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private ExpeditionProjectileDisplay _bowDisplay = null!;
    private Vector2 _bowFacing = Vector2.Right;
    private readonly ExpeditionBowCooldown _ordinaryBow = new();
    private readonly Dictionary<ulong, uint> _bowImpacts = [];
    private ChargedDraw? _chargedDraw;
    private ulong _lastChargeSequence;
    private ulong _chargedReadyTick;

    private BackendRangedSkills RangedSkills => _managedGrant?.Map?.RangedSkills ?? BackendRangedSkills.Defaults;

    private void InitializeExpeditionBow()
    {
        _bowDisplay = new ExpeditionProjectileDisplay { Name = "ExpeditionProjectiles", ZIndex = 1 };
        AddChild(_bowDisplay);
        _hud.BowRequested += () => QueueExpeditionBow(aimAtMouse: false);
        _hud.ChargedBowRequested += () => QueueExpeditionBow(aimAtMouse: false, charged: true);
    }

    private void ResetExpeditionBow()
    {
        _ordinaryBow.Reset();
        _lastChargeSequence = _chargedReadyTick = 0;
        ClearBowPresentation();
        _bowFacing = Vector2.Right;
    }

    private void ClearBowPresentation()
    {
        _chargedDraw = null;
        foreach (var sequence in _bowImpacts.Keys.ToArray())
            ClearBowImpact(sequence, cancel: true);
        _bowDisplay.Clear();
    }

    private bool CanQueueBow(GameClient client, ActorState local, bool charged)
    {
        if (local.Health <= 0 || !_roundRevision.HasValue)
            return false;
        var tick = client.NextActionTick;
        if (!charged)
            return tick >= _ordinaryBow.ReadyTick;

        var readyAfterRelease = local.ChargedReleaseTick == 0 ? 0 :
            local.ChargedReleaseTick + RangedSkills.Charged.CooldownTicks(client.TickRate);
        return local.CanUseChargedBow && _chargedDraw is null && tick >= _chargedReadyTick &&
            tick >= local.ChargedReadyTick && tick >= readyAfterRelease;
    }

    private void QueueExpeditionBow(bool aimAtMouse, bool charged = false)
    {
        if (!IsExpedition || _lobby.Visible || _traversing || _client is not { State: ClientState.Active } client ||
            _roundRevision is not { } revision || !client.TryRenderLocal(out var actor) ||
            !CanQueueBow(client, actor.State, charged))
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
        var skill = charged ? RangedSkills.Charged : RangedSkills.Ordinary;
        if (!ExplorationProjectiles.TryPreviewBowStep(skill, client.TickRate, aim, out var step))
            return;
        var issuedTick = client.NextActionTick;
        ulong sequence;
        var queued = charged ? client.TryQueueExpeditionChargedBow(revision, aim, out sequence) :
            client.TryQueueExpeditionBow(revision, aim, out sequence);
        if (!queued)
            return;

        _bowFacing = direction;
        var position = SampleWorldPosition(actor);
        var lifetime = (double)skill.LifetimeTicks(client.TickRate) / client.TickRate;
        var cooldown = skill.CooldownTicks(client.TickRate);
        var damage = Math.Min(1_000_000, skill.Damage + actor.State.RangedDamageBonus);
        if (charged)
        {
            var charge = skill.ChargeTicks(client.TickRate);
            _lastChargeSequence = sequence;
            _chargedReadyTick = issuedTick + charge + cooldown;
            _pending.Add(sequence, ArenaAction.ChargedBow);
            _chargedDraw = new(sequence, step, (double)charge / client.TickRate, lifetime, damage);
            _bowDisplay.ShowLocalCharge(position, step, 0);
            _hud.SetChargedBow(visible: true, enabled: false, charging: true);
        }
        else
        {
            _ordinaryBow.Start(sequence, issuedTick, cooldown);
            _pending.Add(sequence, ArenaAction.Bow);
            _hud.SetBowEnabled(false);
            _bowDisplay.ShowLocalRelease(sequence, position, step, lifetime, damage);
        }
    }

    private void ApplyBowReceipt(ActionReceipt receipt, GameClient client, bool charged)
    {
        if (!charged)
            _ordinaryBow.Resolve(receipt, RangedSkills.Ordinary.CooldownTicks(client.TickRate));
        else if (_lastChargeSequence == receipt.Sequence)
        {
            var skill = RangedSkills.Charged;
            if (receipt.Code == ResultCode.Applied)
                _chargedReadyTick = receipt.Tick + skill.ChargeTicks(client.TickRate) + skill.CooldownTicks(client.TickRate);
            else if (receipt.Code != ResultCode.AlreadyProcessed)
                _lastChargeSequence = _chargedReadyTick = 0;
        }
        if (receipt.Code == ResultCode.Applied)
            return;
        if (_chargedDraw?.Sequence == receipt.Sequence)
            CloseChargedDraw();
        _bowDisplay.CancelLocalRelease(receipt.Sequence);
        ClearBowImpact(receipt.Sequence, cancel: true);
        if (receipt.Code is ResultCode.Expired or ResultCode.Rejected)
            _hud.ShowFeedback(charged ? "蓄力箭未能发射" : "长弓未能发射");
    }

    private void UpdateExpeditionBow(GameClient client, Vector2 movement, double elapsed)
    {
        if (!IsExpedition)
            return;
        if (movement.LengthSquared() > 0)
            _bowFacing = movement.Normalized();
        _bowDisplay.Present(client, elapsed, DummyId, PreviewBowImpact);
        foreach (var notice in client.Events)
        {
            if (notice.TryReadChargeCancellation(out var command) && command.ActorId == client.ActorId)
            {
                if (_chargedDraw?.Sequence == command.Sequence)
                    CloseChargedDraw();
                _bowDisplay.CancelLocalRelease(command.Sequence);
                ClearBowImpact(command.Sequence, cancel: true);
                if (_lastChargeSequence == command.Sequence)
                    _lastChargeSequence = _chargedReadyTick = 0;
                _hud.ShowFeedback("蓄力中断");
                continue;
            }
            if (!notice.TryReadProjectileResult(out var result))
                continue;
            if (notice.Origin is { } origin)
            {
                if (_chargedDraw?.Sequence == origin.Sequence)
                    CloseChargedDraw();
                if (_bowImpacts.TryGetValue(origin.Sequence, out var guard))
                {
                    var matched = result.Stop == ProjectileStop.Hit && result.Target == guard;
                    if (matched)
                        ResolveGuardLootPrediction(origin.Sequence, notice.Tick);
                    ClearBowImpact(origin.Sequence, cancel: !matched);
                }
            }
            switch (result.Stop)
            {
                case ProjectileStop.Hit:
                    _hud.ShowFeedback("长弓命中");
                    break;
                case ProjectileStop.Blocked:
                    _hud.ShowFeedback("箭被挡住");
                    break;
            }
        }
        if (client.TryRenderLocal(out var local))
        {
            AdvanceChargedDraw(local, elapsed);
            _hud.SetBowEnabled(CanQueueBow(client, local.State, charged: false));
            _hud.SetChargedBow(local.State.CanUseChargedBow, CanQueueBow(client, local.State, charged: true),
                charging: _chargedDraw is not null || local.State.Health > 0 &&
                    local.State.ChargedReleaseTick > client.PredictedTick &&
                    !_bowDisplay.HasAuthoritativeRelease(_lastChargeSequence));
        }
    }

    private void AdvanceChargedDraw(RenderActor actor, double elapsed)
    {
        if (_chargedDraw is not { } draw)
            return;
        if (actor.State.Health <= 0 || !actor.State.CanUseChargedBow || _bowDisplay.HasAuthoritativeRelease(draw.Sequence))
        {
            CloseChargedDraw();
            return;
        }
        draw.Elapsed += elapsed;
        var position = SampleWorldPosition(actor);
        if (draw.Elapsed < draw.Duration)
            _bowDisplay.ShowLocalCharge(position, draw.Step, (float)(draw.Elapsed / draw.Duration));
        else
        {
            CloseChargedDraw();
            _bowDisplay.ShowLocalRelease(draw.Sequence, position, draw.Step, draw.Lifetime, draw.Damage);
        }
    }

    private void CloseChargedDraw()
    {
        _chargedDraw = null;
        _bowDisplay.ClearLocalCharge();
    }

    private void PreviewBowImpact(ulong sequence, BowImpactPreview preview)
    {
        _bowImpacts[sequence] = preview.Guard;
        Fighter(preview.Guard)?.PreviewImpact(sequence, preview.Impact);
        if (preview.Impact.Fatal)
            PreviewGuardLoot(sequence, preview.Guard, preview.GuardPosition);
    }

    private void ClearBowImpact(ulong sequence, bool cancel)
    {
        if (!_bowImpacts.Remove(sequence, out var guard))
            return;
        Fighter(guard)?.ClearImpactPreview(sequence);
        if (cancel)
            CancelGuardLootPrediction(sequence);
    }

    private sealed class ChargedDraw(ulong sequence, Position step, double duration, double lifetime, int damage)
    {
        public ulong Sequence { get; } = sequence;
        public Position Step { get; } = step;
        public double Duration { get; } = duration;
        public double Lifetime { get; } = lifetime;
        public int Damage { get; } = damage;
        public double Elapsed { get; set; }
    }
}
