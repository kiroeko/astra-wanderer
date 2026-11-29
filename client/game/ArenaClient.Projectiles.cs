using Astra.Network;
using Astra.Network.Wire;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private ExpeditionProjectileDisplay _bowDisplay = null!;
    private Vector2 _bowFacing = Vector2.Right;
    private ulong _bowPending;
    private ulong _bowReadyTick;

    private void InitializeExpeditionBow()
    {
        _bowDisplay = new ExpeditionProjectileDisplay { Name = "ExpeditionProjectiles", ZIndex = 1 };
        AddChild(_bowDisplay);
        _hud.BowRequested += () => QueueExpeditionBow(aimAtMouse: false);
    }

    private void ResetExpeditionBow()
    {
        _bowPending = _bowReadyTick = 0;
        _bowFacing = Vector2.Right;
        _bowDisplay.Clear();
    }

    private bool CanQueueBow(GameClient client) =>
        _bowPending == 0 && client.LatestTick >= _bowReadyTick && _roundRevision.HasValue &&
        client.TryRenderLocal(out var local) && local.State.Health > 0;

    private void QueueExpeditionBow(bool aimAtMouse)
    {
        if (!IsExpedition || _lobby.Visible || _traversing || _client is not { State: ClientState.Active } client ||
            !CanQueueBow(client) || _roundRevision is not { } revision)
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
        if (!client.TryQueueExpeditionBow(revision, aim, out var sequence))
            return;

        _bowFacing = direction;
        _bowPending = sequence;
        _pending.Add(sequence, ArenaAction.Bow);
        _hud.SetBowEnabled(false);
        _bowDisplay.ShowLocalRelease(_bowDisplay.ToLocal(_player.GlobalPosition),
            Project(direction.X, direction.Y).Normalized());
    }

    private void ApplyBowReceipt(ActionReceipt receipt, GameClient client)
    {
        if (receipt.Sequence != _bowPending)
            return;
        _bowPending = 0;
        if (receipt.Code == ResultCode.Applied)
            _bowReadyTick = receipt.Tick + client.TickRate;
        else
        {
            _bowDisplay.CancelLocalRelease();
            _hud.ShowFeedback("长弓未能发射");
        }
    }

    private void UpdateExpeditionBow(GameClient client, Vector2 movement, double elapsed)
    {
        if (!IsExpedition)
            return;
        if (movement.LengthSquared() > 0)
            _bowFacing = movement.Normalized();
        _hud.SetBowEnabled(CanQueueBow(client));
        _bowDisplay.Present(client, elapsed);
        foreach (var notice in client.Events)
        {
            if (!notice.TryReadProjectileResult(out var result))
                continue;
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
    }
}
