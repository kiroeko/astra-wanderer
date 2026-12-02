using Astra.Network;

namespace Astra.Game;

public partial class ArenaClient
{
    private readonly Dictionary<ulong, GuardLootPreview> _guardLootPreviews = [];

    private void PreviewGuardLoot(ulong sequence, uint guard, Position position)
    {
        if (_client is null || _managedGrant?.Map is not { PreviewGuardDrop: not null } map || guard < DummyId ||
            map.NoGuardLootPreview?.Contains(guard) == true ||
            _guardLootPreviews.Values.Any(preview => preview.Guard == guard))
            return;
        foreach (var actor in _client.LatestActors)
        {
            if (actor.Id != guard || actor.GuardDropQuantity == 0)
                continue;
            _guardLootPreviews.Add(sequence, new(sequence, guard, position, _client.Epoch, _client.LatestTick));
            RedrawLootPreviews();
            return;
        }
    }

    private void ObserveDefeatedGuard(WorldNotice notice)
    {
        if (!IsExpedition || notice.Target < DummyId)
            return;
        _explorationPollDue = 0;
        foreach (var preview in _guardLootPreviews.Values)
            if (preview.Guard == notice.Target && preview.DefeatTick == 0 && notice.Tick >= preview.AfterTick)
            {
                preview.DefeatTick = notice.Tick;
                preview.Remaining = Math.Max(preview.Remaining, 3);
            }
    }

    private void ResolveGuardLootPrediction(ulong sequence, ulong impact)
    {
        if (_guardLootPreviews.TryGetValue(sequence, out var preview) && preview.DefeatTick != impact)
            CancelGuardLootPrediction(sequence);
    }

    private void CancelGuardLootPrediction(ulong sequence)
    {
        if (!_guardLootPreviews.Remove(sequence))
            return;
        RedrawLootPreviews();
    }

    private void ResetLootPreviews()
    {
        _guardLootPreviews.Clear();
        RedrawLootPreviews();
    }

    private void TickGuardLootPreviews(double elapsed)
    {
        if (_guardLootPreviews.Count == 0)
            return;
        foreach (var preview in _guardLootPreviews.Values.ToArray())
        {
            preview.Remaining -= elapsed;
            if (preview.Remaining <= 0)
                CancelGuardLootPrediction(preview.Sequence);
        }
    }

    private void ReconcileLootPreviews(BackendGrant grant, BackendLoot[] drops)
    {
        if (_guardLootPreviews.Count == 0)
            return;
        foreach (var preview in _guardLootPreviews.Values.ToArray())
        {
            var authoritative = Array.Exists(drops, drop => drop.SourceRoom == grant.Room.Id && drop.RoomEpoch == preview.Epoch &&
                drop.GuardActor == preview.Guard && drop.DefeatTick >= preview.AfterTick &&
                (preview.DefeatTick == 0 || preview.DefeatTick == drop.DefeatTick));
            if (authoritative)
                _guardLootPreviews.Remove(preview.Sequence);
        }
        if (_guardLootPreviews.Values.Any(preview => preview.DefeatTick != 0))
            _explorationPollDue = Math.Min(_explorationPollDue, 0.25);
        RedrawLootPreviews();
    }

    private void RedrawLootPreviews() => _ground.SetLootPreviews(_guardLootPreviews.Values
        .Select(preview => preview.Position).ToArray());

    private async Task CollectLootAsync(BackendGrant grant, BackendLoot loot)
    {
        if (!_claimingLoot.Add(loot.Id))
            return;
        var generation = _explorationGeneration;
        _lootVersion++;
        _hud.ShowFeedback("正在确认拾取");
        try
        {
            var receipt = await _lobby.PickUpAsync(grant, loot.Id);
            _lobby.NotifyInventoryChanged(grant.CharacterId);
            if (IsCurrentExploration(grant, generation))
            {
                _visibleLoot = Array.FindAll(_visibleLoot, item => item.Id != receipt.Id);
                _ground.SetLoot(_visibleLoot);
                ShowPickupReceipt(receipt);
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
                _claimingLoot.Remove(loot.Id);
                _lootVersion++;
                _explorationPollDue = 0;
            }
        }
    }

    private void ShowPickupReceipt(BackendPickup receipt)
    {
        _hud.UpdateExplorationProgress(receipt.Progress);
        _hud.ShowFeedback($"获得 {receipt.Item.Key} × {receipt.Item.Quantity}");
    }

    private sealed class GuardLootPreview(ulong sequence, uint guard, Position position, ulong epoch, ulong afterTick)
    {
        public ulong Sequence { get; } = sequence;
        public uint Guard { get; } = guard;
        public Position Position { get; } = position;
        public ulong Epoch { get; } = epoch;
        public ulong AfterTick { get; } = afterTick;
        public ulong DefeatTick { get; set; }
        public double Remaining { get; set; } = 3;
    }
}
