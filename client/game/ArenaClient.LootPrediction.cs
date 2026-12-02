using Astra.Network;

namespace Astra.Game;

public partial class ArenaClient
{
    private readonly Dictionary<ulong, GuardLootPreview> _guardLootPreviews = [];
    private readonly HashSet<ulong> _queuedLootPickups = [];

    private void PreviewGuardLoot(ulong sequence, uint guard, Position position)
    {
        if (_client is null || _managedGrant?.Map is not { PreviewGuardDrop: { } expected } map || guard < DummyId ||
            map.NoGuardLootPreview?.Contains(guard) == true ||
            _guardLootPreviews.Values.Any(preview => preview.Guard == guard))
            return;
        foreach (var actor in _client.LatestActors)
        {
            if (actor.Id != guard || actor.GuardDropQuantity == 0)
                continue;
            var reward = expected with { Quantity = actor.GuardDropQuantity };
            _guardLootPreviews.Add(sequence, new(sequence, guard, position, _client.Epoch, _client.LatestTick, reward));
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
        // A sent pickup is resolved by its server receipt. A provisional
        // combat correction cannot cancel the authority's accepted request.
        if (_queuedLootPickups.Contains(sequence))
            return;
        if (!_guardLootPreviews.Remove(sequence))
            return;
        RedrawLootPreviews();
    }

    private void ResetLootPreviews()
    {
        _guardLootPreviews.Clear();
        _queuedLootPickups.Clear();
        RedrawLootPreviews();
    }

    private void TickGuardLootPreviews(double elapsed)
    {
        if (_guardLootPreviews.Count == 0)
            return;
        foreach (var preview in _guardLootPreviews.Values.ToArray())
        {
            if (_queuedLootPickups.Contains(preview.Sequence))
                continue;
            preview.Remaining -= elapsed;
            if (preview.Remaining <= 0)
                CancelGuardLootPrediction(preview.Sequence);
        }
    }

    private GuardLootPreview? NearbyLootPreview(Position position) => _guardLootPreviews.Values
            .Where(preview => !_queuedLootPickups.Contains(preview.Sequence) &&
                DistanceSquared(preview.Position, position) <= PickupDistance * PickupDistance &&
                CanReachInteraction(position, preview.Position))
            .MinBy(preview => DistanceSquared(preview.Position, position));

    private async void QueueProvisionalPickup(BackendGrant grant, GuardLootPreview preview)
    {
        if (!_queuedLootPickups.Add(preview.Sequence))
            return;
        var generation = _explorationGeneration;
        var request = Guid.NewGuid().ToString("N");
        // Preserve the input value for retries. The event might arrive while
        // the prepare response is in flight.
        var observed = preview.DefeatTick;
        var pending = _lobby.BeginItemAcquisition(grant.CharacterId, preview.Expected);
        _lootVersion++;
        _explorationPollDue = 0;
        _hud.ShowFeedback($"正在拾取 {preview.Expected.Key} × {preview.Expected.Quantity} · 待确认");
        RedrawLootPreviews();
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(9));
        var confirmed = false;
        try
        {
            try
            {
                await _lobby.PreparePickupAsync(grant, request, preview.Epoch, preview.Guard, preview.AfterTick, observed, timeout.Token);
            }
            catch (Exception error) when (PendingPickupRetry(error) && IsCurrentExploration(grant, generation))
            {
                await _lobby.PreparePickupAsync(grant, request, preview.Epoch, preview.Guard, preview.AfterTick, observed, timeout.Token);
            }
            while (IsCurrentExploration(grant, generation))
            {
                try
                {
                    var resolution = await _lobby.ResolvePickupAsync(grant, request, timeout.Token);
                    if (resolution.Receipt is { } receipt)
                    {
                        confirmed = true;
                        if (IsCurrentExploration(grant, generation))
                        {
                            _visibleLoot = Array.FindAll(_visibleLoot, item => item.Id != receipt.Id);
                            RedrawAvailableLoot();
                            ShowPickupReceipt(receipt);
                        }
                        break;
                    }
                }
                catch (Exception error) when (PendingPickupRetry(error) && !timeout.IsCancellationRequested)
                {
                    // Retry with the same stored pose and request key.
                }
                await Task.Delay(250, timeout.Token);
            }
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error) || error is OperationCanceledException)
        {
            if (IsCurrentExploration(grant, generation))
                _hud.ShowFeedback(error is BackendException { Code: "pickup_intent_expired" } or OperationCanceledException
                    ? "拾取未确认" : BackendLobby.Describe(error));
        }
        finally
        {
            _lobby.FinishItemAcquisition(pending, confirmed);
            if (IsCurrentExploration(grant, generation))
            {
                _queuedLootPickups.Remove(preview.Sequence);
                _guardLootPreviews.Remove(preview.Sequence);
                RedrawLootPreviews();
                _lootVersion++;
                _explorationPollDue = 0;
            }
        }
    }

    private static bool PendingPickupRetry(Exception error) => error is HttpRequestException or TaskCanceledException ||
        error is BackendException backend && (int)backend.Status >= 500;

    private BackendLoot[] AcceptCanonicalExplorationLoot(BackendGrant grant, BackendLoot[] drops)
    {
        if (_guardLootPreviews.Count == 0)
            return drops;
        HashSet<string>? pending = null;
        foreach (var preview in _guardLootPreviews.Values.ToArray())
        {
            var match = Array.Find(drops, drop => drop.SourceRoom == grant.Room.Id && drop.RoomEpoch == preview.Epoch &&
                drop.GuardActor == preview.Guard && drop.DefeatTick >= preview.AfterTick &&
                (preview.DefeatTick == 0 || preview.DefeatTick == drop.DefeatTick));
            if (match is null)
                continue;
            if (_queuedLootPickups.Contains(preview.Sequence))
                (pending ??= []).Add(match.Id);
            else
                _guardLootPreviews.Remove(preview.Sequence);
        }
        if (_queuedLootPickups.Count != 0 || _guardLootPreviews.Values.Any(preview => preview.DefeatTick != 0))
            _explorationPollDue = Math.Min(_explorationPollDue, 0.25);
        RedrawLootPreviews();
        return pending is null ? drops : Array.FindAll(drops, drop => !pending.Contains(drop.Id));
    }

    private void RedrawLootPreviews() => _ground.SetLootPreviews(_guardLootPreviews.Values
        .Where(preview => !_queuedLootPickups.Contains(preview.Sequence)).Select(preview => preview.Position).ToArray());

    private void RedrawAvailableLoot() =>
        _ground.SetLoot(Array.FindAll(_visibleLoot, item => !_claimingLoot.Contains(item.Id)));

    private async Task CollectLootAsync(BackendGrant grant, BackendLoot loot)
    {
        if (!_claimingLoot.Add(loot.Id))
            return;
        var generation = _explorationGeneration;
        var pending = _lobby.BeginItemAcquisition(grant.CharacterId, loot.Item);
        _lootVersion++;
        RedrawAvailableLoot();
        _hud.ShowFeedback($"正在拾取 {loot.Item.Key} × {loot.Item.Quantity} · 待确认");
        var confirmed = false;
        try
        {
            var receipt = await _lobby.PickUpAsync(grant, loot.Id);
            confirmed = true;
            if (IsCurrentExploration(grant, generation))
            {
                _visibleLoot = Array.FindAll(_visibleLoot, item => item.Id != loot.Id);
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
            _lobby.FinishItemAcquisition(pending, confirmed);
            if (IsCurrentExploration(grant, generation))
            {
                _claimingLoot.Remove(loot.Id);
                _lootVersion++;
                RedrawAvailableLoot();
                _explorationPollDue = 0;
            }
        }
    }

    private void ShowPickupReceipt(BackendPickup receipt)
    {
        _hud.UpdateExplorationProgress(receipt.Progress);
        _hud.ShowFeedback($"获得 {receipt.Item.Key} × {receipt.Item.Quantity}");
    }

    private sealed class GuardLootPreview(ulong sequence, uint guard, Position position, ulong epoch, ulong afterTick, BackendItem expected)
    {
        public ulong Sequence { get; } = sequence;
        public uint Guard { get; } = guard;
        public Position Position { get; } = position;
        public ulong Epoch { get; } = epoch;
        public ulong AfterTick { get; } = afterTick;
        public BackendItem Expected { get; } = expected;
        public ulong DefeatTick { get; set; }
        public double Remaining { get; set; } = 3;
    }
}

public partial class BackendLobby
{
    internal async Task PreparePickupAsync(BackendGrant grant, string request, ulong epoch, uint guard,
        ulong after, ulong observed, CancellationToken stop)
    {
        using var active = CancellationTokenSource.CreateLinkedTokenSource(stop, _lifetime.Token);
        await _backend!.PreparePickupAsync(grant.Room.Id, grant.CharacterId, request, epoch, guard, after, observed, active.Token);
    }

    internal async Task<BackendPickupIntent> ResolvePickupAsync(BackendGrant grant, string request, CancellationToken stop)
    {
        using var active = CancellationTokenSource.CreateLinkedTokenSource(stop, _lifetime.Token);
        return await _backend!.ResolvePickupAsync(grant.Room.Id, grant.CharacterId, request, active.Token);
    }
}
