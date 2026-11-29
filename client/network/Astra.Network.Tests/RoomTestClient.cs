using System.Diagnostics;
using Astra.Network;

/// <summary>Drives one real SDK connection, one wait at a time. The caller owns the HTTP room and reservation.</summary>
internal sealed class RoomTestClient : IDisposable
{
    internal readonly record struct RecordObservation(RoomRecordKey Key, ulong Epoch, ulong Tick, ReadOnlyMemory<byte>? Value);

    private readonly GameClient client;
    private readonly BackendRoom room;
    private readonly TimeSpan timeout;
    private readonly Dictionary<ulong, ActionReceipt?> receipts = [];
    private bool snapshotBaseline, recordBaseline, disposed;
    private int waiting;

    private RoomTestClient(BackendClient api, BackendGrant grant, TimeSpan timeout)
    {
        if (timeout <= TimeSpan.Zero) throw new ArgumentOutOfRangeException(nameof(timeout));
        room = grant.Room;
        this.timeout = timeout;
        var host = room.Node;
        client = new GameClient(new ClientOptions { AllowDirectIp = host.DirectIp,
            ExpectedUdpHost = host.DirectIp ? null : host.UdpIdentity, MapCollision = api.CreateMapCollision(grant.Map) });
        try
        {
            client.AuthorityUpdated += ObserveAuthority;
            client.Connect(host.Udp, room.Id, grant.GetTicketBytes());
        }
        catch { Dispose(); throw; }
    }

    internal static async Task<RoomTestClient> ConnectAsync(BackendClient api, BackendGrant grant,
        TimeSpan timeout, CancellationToken stop)
    {
        await api.PrepareUdpAsync(grant.Room.Node, stop);
        var fixture = new RoomTestClient(api, grant, timeout);
        try
        {
            await fixture.AwaitAsync("initial actor and record baselines",
                () => fixture.snapshotBaseline && fixture.recordBaseline && fixture.client.RecordsReady, stop);
            return fixture;
        }
        catch { fixture.Dispose(); throw; }
    }

    private void ObserveAuthority(AuthorityUpdate update)
    {
        if (!update.Baseline) return;
        if (update.Stream == AuthorityStream.Snapshot) snapshotBaseline = true;
        if (update.Stream == AuthorityStream.Records) recordBaseline = true;
    }

    internal ulong Tick => client.LatestTick;
    internal GameClient Connection => client;

    internal async Task<ulong> NextSnapshotAsync(CancellationToken stop)
    {
        var after = Tick;
        await AwaitAsync($"authoritative snapshot after tick {after}", () => Tick > after, stop);
        return Tick;
    }

    internal async Task<ActorState> WaitForLocalActorAsync(string description, Func<ActorState, bool> matches,
        ulong atOrAfter, CancellationToken stop)
    {
        ActorState found = default;
        await AwaitAsync($"{description} at or after snapshot {atOrAfter}", () =>
        {
            if (Tick < atOrAfter) return false;
            foreach (var actor in client.LatestActors)
                if (actor.Id == client.ActorId && matches(actor)) { found = actor; return true; }
            return false;
        }, stop);
        return found;
    }

    internal ulong QueueAction(uint kind, ReadOnlySpan<byte> payload)
    {
        CheckIdle();
        if (!client.TryQueueAction(kind, payload, out var sequence))
            throw new InvalidOperationException($"Could not queue action kind {kind}. {Status()}");
        receipts.Add(sequence, null);
        return sequence;
    }

    internal async Task<ActionReceipt> WaitForReceiptAsync(ulong sequence, CancellationToken stop)
    {
        if (!receipts.ContainsKey(sequence)) throw new ArgumentException("No outstanding request for this sequence.", nameof(sequence));
        await AwaitAsync($"command receipt sequence {sequence}", () => receipts[sequence].HasValue, stop);
        var receipt = receipts[sequence]!.Value;
        receipts.Remove(sequence);
        return receipt;
    }

    internal RecordObservation ObserveRecord(RoomRecordKey key)
    {
        CheckIdle();
        return new(key, client.Epoch, client.RecordsTick, RecordValue(key));
    }

    internal async Task<RecordObservation> WaitForRecordChangeAsync(RecordObservation previous,
        Func<ReadOnlyMemory<byte>?, bool> matches, CancellationToken stop, TimeSpan? waitTimeout = null)
    {
        if (previous.Epoch != client.Epoch) throw new ArgumentException("Record observation belongs to a different room epoch.");
        await AwaitAsync($"changed {previous.Key.Collection}/{previous.Key.Id} after record tick {previous.Tick}", () =>
        {
            if (client.RecordsTick <= previous.Tick) return false;
            var current = RecordValue(previous.Key);
            bool changed = current.HasValue != previous.Value.HasValue ||
                (current.HasValue && !current.Value.Span.SequenceEqual(previous.Value!.Value.Span));
            return changed && matches(current);
        }, stop, waitTimeout);
        return ObserveRecord(previous.Key);
    }

    private ReadOnlyMemory<byte>? RecordValue(RoomRecordKey key) =>
        client.Records.TryGetValue(key, out var value) ? value : (ReadOnlyMemory<byte>?)null;

    private string Status() => $"Room={room.Mode}/{room.Id}, host={room.Node.Id}, state={client.State}, " +
        $"epoch={client.Epoch}, actor={client.ActorId}, snapshot={Tick}, records={client.RecordsTick}, " +
        $"recordsReady={client.RecordsReady}, pendingActions={client.PendingActions}, " +
        $"failure={client.ServerFailure}, transport={client.TransportReason}, error={client.Error}.";

    private async Task AwaitAsync(string operation, Func<bool> complete, CancellationToken stop, TimeSpan? waitTimeout = null)
    {
        var deadline = waitTimeout ?? timeout;
        if (deadline <= TimeSpan.Zero) throw new ArgumentOutOfRangeException(nameof(waitTimeout));
        ObjectDisposedException.ThrowIf(disposed, this);
        if (Interlocked.Exchange(ref waiting, 1) != 0) throw new InvalidOperationException("Another wait is already driving this client.");
        try
        {
            var clock = Stopwatch.StartNew();
            while (true)
            {
                stop.ThrowIfCancellationRequested();
                if (complete()) return;
                if (clock.Elapsed >= deadline) throw new TimeoutException($"Timed out waiting for {operation}. {Status()}");
                Pump();
                if (complete()) return;
                await Task.Delay(5, stop);
            }
        }
        finally { Volatile.Write(ref waiting, 0); }
    }

    private void Pump()
    {
        client.Update();
        if (client.State is ClientState.Failed or ClientState.Disconnected)
            throw new IOException($"Room connection ended. {Status()}");
        // Results live for one Update. Preserve every requested receipt until its own waiter consumes it.
        foreach (var receipt in client.Results)
            if (receipts.ContainsKey(receipt.Sequence)) receipts[receipt.Sequence] = receipt;
    }

    private void CheckIdle()
    {
        ObjectDisposedException.ThrowIf(disposed, this);
        if (Volatile.Read(ref waiting) != 0) throw new InvalidOperationException("Finish the active wait before using this client.");
    }

    public void Dispose()
    {
        if (disposed) return;
        CheckIdle();
        disposed = true;
        client.AuthorityUpdated -= ObserveAuthority;
        client.Dispose();
        receipts.Clear();
    }
}
