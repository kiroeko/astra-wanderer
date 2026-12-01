using System.Buffers.Binary;
using Astra.Network;
using Astra.Network.Wire;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private ConfirmationDialog _confirmDungeonRetry = null!;
    private BackendDungeonRun? _dungeonRun;
    private (BackendGrant Grant, uint Attempt)? _retryChoice;
    private bool _requestingDungeonRetry;
    private uint? _paidDungeonRetry;

    private void InitializeDungeonRetry()
    {
        _confirmDungeonRetry = new ConfirmationDialog
        {
            Name = "DungeonRetryConfirmation",
            Title = "再次挑战秘境",
            MinSize = new Vector2I(360, 0),
            Exclusive = true,
        };
        AddChild(_confirmDungeonRetry);
        _confirmDungeonRetry.GetOkButton().Text = "消耗并再战";
        _confirmDungeonRetry.GetCancelButton().Text = "取消";
        _confirmDungeonRetry.Canceled += () => _retryChoice = null;
        _confirmDungeonRetry.Confirmed += () =>
        {
            var choice = _retryChoice;
            _retryChoice = null;
            if (choice is { } retry && ReferenceEquals(_managedGrant, retry.Grant) &&
                _dungeonRun is { Phase: "failed" } run && run.Attempt == retry.Attempt)
                _ = ConfirmDungeonRetryAsync(retry.Grant, retry.Attempt);
        };
    }

    private void ResetDungeonRun()
    {
        _dungeonRun = null;
        _retryChoice = null;
        _requestingDungeonRetry = false;
        _paidDungeonRetry = null;
        _confirmDungeonRetry?.Hide();
    }

    private void SetDungeonRun(BackendGrant grant, BackendDungeonRun? run)
    {
        var prior = _dungeonRun;
        _dungeonRun = run;
        if (prior is not null && (run?.Phase != "failed" || prior.Attempt != run.Attempt))
        {
            _retryChoice = null;
            _confirmDungeonRetry.Hide();
        }
        if (prior is not null && run is not null && run.Attempt > prior.Attempt)
        {
            _paidDungeonRetry = null;
            _lobby.NotifyInventoryChanged(grant.CharacterId);
        }
        if (prior is not null && run is { Attempt: > 1 } && run.Phase != "preparing" &&
            (run.Attempt > prior.Attempt || prior.Phase == "preparing"))
        {
            _hud.ShowFeedback($"开始第 {run.Attempt} 次挑战");
        }
    }

    private void OfferDungeonRetry()
    {
        if (_lobby.Visible || _traversing || _leaving || _requestingDungeonRetry ||
            _managedGrant is not { } grant || _dungeonRun is not { Phase: "failed", Retry: { } price } run ||
            _paidDungeonRetry == run.Attempt)
            return;
        _retryChoice = (grant, run.Attempt);
        _confirmDungeonRetry.DialogText = $"消耗 {price.Key} × {price.Quantity}\n全队将从秘境起点重新挑战";
        _confirmDungeonRetry.PopupCentered();
    }

    private async Task ConfirmDungeonRetryAsync(BackendGrant grant, uint attempt)
    {
        _requestingDungeonRetry = true;
        var generation = _explorationGeneration;
        _hud.ShowFeedback("正在确认再战…");
        try
        {
            var receipt = await _lobby.ConfirmDungeonRetryAsync(grant, attempt);
            if (IsCurrentExploration(grant, generation))
            {
                if (receipt.State == "refunded")
                    _hud.ShowFeedback("挑战已结束，再战道具已退回");
                else if (_dungeonRun?.Attempt == attempt)
                    _paidDungeonRetry = attempt;
                _lobby.NotifyInventoryChanged(grant.CharacterId);
            }
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (IsCurrentExploration(grant, generation))
                _hud.ShowFeedback(BackendLobby.Describe(error));
        }
        finally
        {
            if (IsCurrentExploration(grant, generation))
            {
                _requestingDungeonRetry = false;
                _explorationPollDue = 0;
            }
        }
    }

    private void QueueAllyRevival()
    {
        if (!IsExpedition || _sessionFinished || _client is not { State: ClientState.Active } client ||
            !client.TryRenderLocal(out var local) || local.State.Health <= 0)
            return;
        uint target = 0;
        var distance = long.MaxValue;
        foreach (var actor in client.LatestActors)
        {
            if (actor.Id >= DummyId || actor.Id == local.State.Id || actor.Health != 0)
                continue;
            var next = DistanceSquared(local.State.Position, actor.Position);
            if (next < distance)
            {
                distance = next;
                target = actor.Id;
            }
        }
        if (target == 0)
            return;
        var payload = new byte[8];
        BinaryPrimitives.WriteUInt32LittleEndian(payload, local.State.MotionRevision);
        BinaryPrimitives.WriteUInt32LittleEndian(payload.AsSpan(4), target);
        _hud.ShowFeedback("正在施放复活技能…");
        _ = SendAllyRevivalAsync(client, payload);
    }

    private async Task SendAllyRevivalAsync(GameClient client, byte[] payload)
    {
        try
        {
            var receipt = await client.RequestAsync(6, payload, TimeSpan.FromSeconds(3));
            if (!_exiting && ReferenceEquals(client, _client))
                _hud.ShowFeedback(receipt.Code == ResultCode.Applied ? "复活技能已触发" : "当前角色无法复活该目标");
        }
        catch (Exception error) when (error is InvalidOperationException or TimeoutException or OperationCanceledException)
        {
            if (!_exiting && ReferenceEquals(client, _client))
                _hud.ShowFeedback("暂未收到复活技能确认");
        }
    }
}

public partial class BackendLobby
{
    internal Task<BackendDungeonRetryReceipt> ConfirmDungeonRetryAsync(BackendGrant grant, uint attempt) =>
        _backend!.ConfirmDungeonRetryAsync(grant, attempt, _lifetime.Token);
}
