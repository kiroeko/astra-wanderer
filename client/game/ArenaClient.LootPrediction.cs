using Astra.Network;

namespace Astra.Game;

public partial class ArenaClient
{
    private readonly Dictionary<ulong, GuardLootPreview> _guardLootPreviews = [];
    private ulong _queuedLootPickup;

    private void PreviewGuardLoot(ulong sequence, uint guard, Position position)
    {
        if (_client is null || _managedGrant?.Map?.PreviewGuardDrop is not { } expected || guard < DummyId ||
            _guardLootPreviews.Values.Any(preview => preview.Guard == guard))
            return;
        _guardLootPreviews.Add(sequence, new(sequence, guard, position, _client.Epoch, _client.LatestTick, expected));
        RedrawLootPreviews();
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
        if (_queuedLootPickup == sequence)
            return;
        if (!_guardLootPreviews.Remove(sequence))
            return;
        RedrawLootPreviews();
    }

    private void ResetLootPreviews()
    {
        _guardLootPreviews.Clear();
        _queuedLootPickup = 0;
        RedrawLootPreviews();
    }

    private void TickGuardLootPreviews(double elapsed)
    {
        if (_guardLootPreviews.Count == 0)
            return;
        foreach (var preview in _guardLootPreviews.Values.ToArray())
        {
            if (preview.Sequence == _queuedLootPickup)
                continue;
            preview.Remaining -= elapsed;
            if (preview.Remaining <= 0)
                CancelGuardLootPrediction(preview.Sequence);
        }
    }

    private GuardLootPreview? NearbyLootPreview(Position position) => _queuedLootPickup != 0 ? null :
        _guardLootPreviews.Values.Where(preview => DistanceSquared(preview.Position, position) <= PickupDistance * PickupDistance)
            .MinBy(preview => DistanceSquared(preview.Position, position));

    private async void QueueProvisionalPickup(BackendGrant grant, GuardLootPreview preview)
    {
        if (_queuedLootPickup != 0)
            return;
        var request = Guid.NewGuid().ToString("N");
        // Preserve the input value for retries. The event might arrive while
        // the prepare response is in flight.
        var observed = preview.DefeatTick;
        _queuedLootPickup = preview.Sequence;
        _explorationPollDue = 0;
        _hud.ShowFeedback($"正在拾取 {preview.Expected.Key} × {preview.Expected.Quantity} · 待确认");
        RedrawLootPreviews();
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(9));
        try
        {
            try
            {
                await _lobby.PreparePickupAsync(grant, request, preview.Epoch, preview.Guard, preview.AfterTick, observed, timeout.Token);
            }
            catch (Exception error) when (PendingPickupRetry(error) && PickupStillPending(grant, preview))
            {
                await _lobby.PreparePickupAsync(grant, request, preview.Epoch, preview.Guard, preview.AfterTick, observed, timeout.Token);
            }
            while (PickupStillPending(grant, preview))
            {
                try
                {
                    var resolution = await _lobby.ResolvePickupAsync(grant, request, timeout.Token);
                    if (resolution.Receipt is { } receipt && PickupStillPending(grant, preview))
                    {
                        _lootVersion++;
                        _hud.UpdateExplorationProgress(receipt.Progress);
                        _hud.ShowFeedback($"获得 {receipt.Item.Key} × {receipt.Item.Quantity}，经验 +{receipt.Experience}");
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
            if (PickupStillPending(grant, preview))
                _hud.ShowFeedback(error is BackendException { Code: "pickup_intent_expired" } or OperationCanceledException
                    ? "拾取未确认" : BackendLobby.Describe(error));
        }
        finally
        {
            if (PickupStillPending(grant, preview))
            {
                _queuedLootPickup = 0;
                _guardLootPreviews.Remove(preview.Sequence);
                RedrawLootPreviews();
                _explorationPollDue = 0;
            }
        }
    }

    private bool PickupStillPending(BackendGrant grant, GuardLootPreview preview) =>
        !_exiting && ReferenceEquals(grant, _managedGrant) && _queuedLootPickup == preview.Sequence;

    private static bool PendingPickupRetry(Exception error) => error is HttpRequestException or TaskCanceledException ||
        error is BackendException backend && (int)backend.Status >= 500;

    private BackendLoot[] AcceptCanonicalExplorationLoot(BackendGrant grant, BackendLoot[] drops)
    {
        if (_guardLootPreviews.Count == 0)
            return drops;
        BackendLoot? pending = null;
        foreach (var preview in _guardLootPreviews.Values.ToArray())
        {
            var match = Array.Find(drops, drop => drop.SourceRoom == grant.Room.Id && drop.RoomEpoch == preview.Epoch &&
                drop.GuardActor == preview.Guard && drop.DefeatTick >= preview.AfterTick &&
                (preview.DefeatTick == 0 || preview.DefeatTick == drop.DefeatTick));
            if (match is null)
                continue;
            if (_queuedLootPickup == preview.Sequence)
                pending = match;
            else
                _guardLootPreviews.Remove(preview.Sequence);
        }
        if (_queuedLootPickup != 0 || _guardLootPreviews.Values.Any(preview => preview.DefeatTick != 0))
            _explorationPollDue = Math.Min(_explorationPollDue, 0.25);
        RedrawLootPreviews();
        return pending is null ? drops : Array.FindAll(drops, drop => drop.Id != pending.Id);
    }

    private void RedrawLootPreviews() => _ground.SetLootPreviews(_guardLootPreviews.Values
        .Where(preview => preview.Sequence != _queuedLootPickup).Select(preview => preview.Position).ToArray());

    private async Task CollectLootAsync(BackendGrant grant, BackendLoot loot)
    {
        _lootVersion++;
        _visibleLoot = Array.FindAll(_visibleLoot, item => item.Id != loot.Id);
        _ground.SetLoot(_visibleLoot);
        _hud.ShowFeedback("正在拾取…");
        try
        {
            var receipt = await _lobby.PickUpAsync(grant, loot.Id);
            if (_exiting || !ReferenceEquals(grant, _managedGrant))
                return;
            _hud.UpdateExplorationProgress(receipt.Progress);
            _hud.ShowFeedback($"获得 {receipt.Item.Key} × {receipt.Item.Quantity}，经验 +{receipt.Experience}");
            _explorationPollDue = 0;
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (!_exiting && ReferenceEquals(grant, _managedGrant))
            {
                _visibleLoot = [.. _visibleLoot, loot];
                _ground.SetLoot(_visibleLoot);
                _hud.ShowFeedback(BackendLobby.Describe(error));
                _explorationPollDue = 0;
            }
        }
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
