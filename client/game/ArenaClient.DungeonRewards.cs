using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaClient
{
    private ConfirmationDialog _dungeonExchange = null!;
    private BackendDungeonCompletion? _dungeonCompletion;
    private bool _claimingDungeonReward;
    private (BackendGrant Grant, BackendDungeonReward Reward)? _pendingExchange;

    private void InitializeDungeonRewards()
    {
        _dungeonExchange = new ConfirmationDialog
        {
            Name = "DungeonRewardConfirmation",
            Title = "兑换秘境奖励",
            MinSize = new Vector2I(360, 0),
            Exclusive = true,
        };
        AddChild(_dungeonExchange);
        _dungeonExchange.GetOkButton().Text = "确认兑换";
        _dungeonExchange.GetCancelButton().Text = "取消";
        _dungeonExchange.Canceled += () => _pendingExchange = null;
        _dungeonExchange.Confirmed += () =>
        {
            if (_pendingExchange is { } request && ReferenceEquals(_managedGrant, request.Grant))
                _ = ClaimDungeonRewardAsync(request.Grant, request.Reward);
            _pendingExchange = null;
        };
    }

    private void ResetDungeonReward()
    {
        _dungeonCompletion = null;
        _claimingDungeonReward = false;
        _pendingExchange = null;
        _dungeonExchange?.Hide();
        _ground.SetDungeonRewardPoint(null);
    }

    private void SetDungeonCompletion(BackendGrant grant, BackendDungeonCompletion? completion)
    {
        var previous = _dungeonCompletion;
        _dungeonCompletion = completion;
        var reward = completion?.Reward;
        _ground.SetDungeonRewardPoint(!_claimingDungeonReward && reward is { Receipt: null } ? reward.Rule.Point : null);
        if (reward is { Rule.Delivery: "on_clear", Receipt: { } receipt } && previous?.Reward?.Receipt?.Id != receipt.Id)
        {
            _hud.ShowFeedback($"已获得 {RewardContents(receipt.Grant)}");
            _lobby.NotifyInventoryChanged(grant.CharacterId);
        }
    }

    private BackendDungeonReward? NearbyDungeonReward(Position position)
    {
        if (!_claimingDungeonReward && _dungeonCompletion?.Reward is { Receipt: null, Rule.Point: { } point } reward &&
            DistanceSquared(position, point.Position) <= (long)point.Radius * point.Radius &&
            CanReachInteraction(position, point.Position))
            return reward;
        return null;
    }

    private void OfferDungeonReward(BackendGrant grant, BackendDungeonReward reward)
    {
        if (reward.Rule.Cost is not { } cost)
        {
            _ = ClaimDungeonRewardAsync(grant, reward);
            return;
        }
        _pendingExchange = (grant, reward);
        _dungeonExchange.DialogText = $"消耗 {RewardContents(cost)}\n领取 {RewardContents(reward.Rule.Grant)}";
        _dungeonExchange.PopupCentered();
    }

    private async Task ClaimDungeonRewardAsync(BackendGrant grant, BackendDungeonReward reward)
    {
        if (_claimingDungeonReward || _interacting || _leaving || _dungeonCompletion?.Reward is not { Receipt: null })
            return;
        _claimingDungeonReward = true;
        var generation = _explorationGeneration;
        var pending = _lobby.BeginItemAcquisition(grant.CharacterId, reward.Rule.Grant.Item);
        _ground.SetDungeonRewardPoint(null);
        _hud.ShowFeedback($"取得 {RewardContents(reward.Rule.Grant)} · 待确认");
        var confirmed = false;
        try
        {
            var receipt = await _lobby.ClaimDungeonRewardAsync(grant);
            confirmed = true;
            if (IsCurrentExploration(grant, generation) && _dungeonCompletion is { } completion)
            {
                _dungeonCompletion = completion with { Reward = reward with { Receipt = receipt } };
                _hud.ShowFeedback($"已获得 {RewardContents(receipt.Grant)}");
            }
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (IsCurrentExploration(grant, generation))
            {
                _ground.SetDungeonRewardPoint(reward.Rule.Point);
                _hud.ShowFeedback(BackendLobby.Describe(error));
            }
        }
        finally
        {
            _lobby.FinishItemAcquisition(pending, confirmed);
            if (confirmed && pending == Guid.Empty)
                _lobby.NotifyInventoryChanged(grant.CharacterId);
            if (IsCurrentExploration(grant, generation))
            {
                _explorationPollDue = 0;
                _claimingDungeonReward = false;
            }
        }
    }

    private static string RewardContents(BackendDungeonAssets bundle)
    {
        var contents = new List<string>();
        if (bundle.Item is { } item)
            contents.Add($"{item.Key} × {item.Quantity}");
        if (bundle.Currencies is { } currencies)
            contents.AddRange(currencies.OrderBy(entry => entry.Key).Select(entry => $"{entry.Key} × {entry.Value}"));
        return string.Join("、", contents);
    }
}

public partial class BackendLobby
{
    internal Task<BackendDungeonRewardReceipt> ClaimDungeonRewardAsync(BackendGrant grant) =>
        ConfirmItemAcquisitionAsync((backend, stop) => backend.ClaimDungeonRewardAsync(grant, stop));
}
