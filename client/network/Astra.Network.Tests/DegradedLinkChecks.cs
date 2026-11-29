using System.Diagnostics;
using Astra.Network;
using Astra.Network.Wire;

internal static class DegradedLinkChecks
{
    private const string Room = "degraded-link";
    private const uint Trigger = 62;
    private const uint Immediate = 71;
    private const uint AfterRecords = 72;
    private const uint LargeActor = 100;
    private const int StatusCount = 2_400;
    private static readonly MoveDirection Forward = new(1, 0);
    private static readonly RoomRecordKey Marker = new("fixture", "weak-link");

    internal static void Run(string directAddress, string relayAddress)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true, PingInterval = TimeSpan.FromMilliseconds(250) };
        // Use the game's reconnect budget while keeping the fixture's shorter
        // attempt deadlines. Fresh fragmented baselines can take several attempts.
        var reconnect = new ReconnectPolicy
        {
            InitialDelay = TimeSpan.FromMilliseconds(350),
            MaxDelay = TimeSpan.FromMilliseconds(700),
            AttemptTimeout = TimeSpan.FromSeconds(2),
        };
        using var healthy = new GameClient(options);
        using var weak = new GameClient(options with
        {
            RoomIdleTimeout = TimeSpan.FromSeconds(3),
            Reconnect = reconnect,
        });
        var direct = new SeatObservations(healthy, "direct");
        var relayed = new SeatObservations(weak, "relayed");
        var recoveryExpected = false;
        var idleRecoveryObserved = false;

        healthy.Connect(directAddress, Room, "healthy"u8);
        Until(() => direct.HasBaseline(1), "the first seat's full baseline");
        weak.Connect(relayAddress, Room, "weak"u8);
        Until(() => relayed.HasBaseline(1) && direct.Sees(2) && relayed.Sees(1), "both seats in the same full view");
        var epoch = healthy.Epoch;
        var originalToken = weak.CopyResumeToken();
        Require(healthy.ActorId == 1 && weak.ActorId == 2 && epoch != 0 && epoch == weak.Epoch && originalToken.Length == 32,
            "The direct and relayed clients did not use distinct seats in the same room instance.");

        var start = direct.QueueProgressProbe();
        var relayedAtImpairment = relayed.Snapshots;
        var impaired = SendPhase(1);
        Until(() => direct.Progressed(start) && healthy.LatestTick >= impaired.Tick + 24,
            "healthy snapshots and inputs during physical downlink degradation");
        var impairedSnapshots = relayed.Snapshots - relayedAtImpairment;
        var impairmentCleared = SendPhase(2);
        Until(() => weak.LatestTick >= impairmentCleared.Tick && relayed.HasMarker(1),
            "the relayed seat's fresh whole view before testing a separate short blackout");

        start = direct.QueueProgressProbe();
        var shortGap = SendPhase(3);
        Until(() => direct.Progressed(start) && direct.HasEvents(shortGap, 2) && healthy.LatestTick >= shortGap.Tick + 18,
            "healthy snapshots, inputs, and effects during the short relayed blackout");
        Require(relayed.HasRecordMarker(1) && weak.LatestTick < shortGap.Tick && !relayed.SawEvent(2),
            "The relayed seat applied data from inside its short blackout or discarded its complete previous view.");

        var sentDuringLoss = relayed.QueueProgressProbe();
        var released = SendPhase(4);
        Until(() => weak.LatestTick >= released.Tick && relayed.HasMarker(2) && relayed.HasEvents(shortGap, 2) &&
            relayed.Progressed(sentDuringLoss), "the relayed connection's full view, reliable effects and input acknowledgements after the short blackout");
        Require(relayed.HasBaseline(1) && weak.ReconnectAttempts == 0 && weak.CopyResumeToken().SequenceEqual(originalToken),
            "The short blackout replaced the original relayed connection.");
        var weakProbes = weak.Probes;
        var weakRtt = weak.RoundTripMilliseconds;
        var weakJitter = weak.JitterMilliseconds;

        start = direct.QueueProgressProbe();
        recoveryExpected = true;
        var longGap = SendPhase(5);
        Until(() => idleRecoveryObserved && direct.Progressed(start) && direct.HasEvents(longGap, 4) &&
            healthy.LatestTick >= longGap.Tick + Math.Max(12u, healthy.TickRate / 2),
            "application idle recovery while the direct seat continues to advance");
        Require(weak.LatestTick < longGap.Tick && !relayed.SawEvent(4),
            $"The relayed seat advanced its view or received a historical effect during the long blackout. Relayed: {relayed}.");

        var recovery = Stopwatch.StartNew();
        SendPhase(6);
        Until(() => relayed.HasBaseline(2) && relayed.HasMarker(4), "automatic same-seat recovery with both complete baselines",
            reconnect.MaxDuration);
        var recoveredAfter = recovery.ElapsedMilliseconds;
        Require(weak.ActorId == 2 && weak.Epoch == epoch && healthy.Epoch == epoch && weak.CopyResumeToken().SequenceEqual(originalToken) &&
            weak.ReconnectAttempts > 0 && relayed.LastSnapshotBaseline >= longGap.Tick && relayed.LastRecordBaseline >= longGap.Tick,
            "Automatic recovery lost the room instance, original seat, resume token, or both fresh baselines.");

        recoveryExpected = false;
        var resumed = relayed.QueueProgressProbe();
        var resumeTick = weak.LatestTick;
        Until(() => relayed.Progressed(resumed) && weak.LatestTick >= resumeTick + 18,
            "new movement and input acknowledgements after relayed recovery");
        Require(!relayed.SawEvent(4) && relayed.HasEvents(shortGap, 2) && direct.HasBaseline(1) && relayed.HasBaseline(2),
            "Recovery replayed historical effects, duplicated a reliable effect, or rejoined the healthy seat.");

        Console.WriteLine(FormattableString.Invariant(
            $"Degraded GNS link verified: direct {direct.Snapshots} whole snapshots (largest same-connection gap {direct.MaxGap} ticks), relayed {relayed.Snapshots} whole snapshots (largest same-connection gap {relayed.MaxGap} ticks), {weak.ReconnectAttempts} recovery attempt(s), {recoveredAfter} ms from release to the full recovery baselines."));
        Console.WriteLine(FormattableString.Invariant(
            $"Relayed SDK before recovery: {impairedSnapshots} whole snapshots during physical impairment, {weakProbes.Acknowledged}/{weakProbes.Sent} probe replies, smoothed RTT {weakRtt:F1} ms, smoothed jitter {weakJitter:F1} ms. Short-blackout effects arrived once; long-blackout effects were not replayed."));

        ActionReceipt SendPhase(byte phase)
        {
            Require(healthy.TryQueueAction(Trigger, [phase], out var sequence), $"Could not queue test phase {phase}.");
            Until(() => direct.Receipts.ContainsKey(sequence), $"direct seat's phase {phase} receipt");
            var receipt = direct.Receipts[sequence];
            Require(receipt.Code == ResultCode.Applied && receipt.Payload.Span.SequenceEqual([phase]),
                $"The authority did not confirm test phase {phase} ({receipt.Code}).");
            return receipt;
        }

        void Until(Func<bool> condition, string description, TimeSpan? timeout = null)
        {
            var elapsed = Stopwatch.StartNew();
            var budget = timeout ?? TimeSpan.FromSeconds(6);
            while (!condition())
            {
                if (elapsed.Elapsed > budget)
                    throw new TimeoutException($"Waiting for {description}. Direct: {direct}; relayed: {relayed}.");
                direct.Pump();
                relayed.Pump();
                if (recoveryExpected && weak.State == ClientState.Reconnecting && !idleRecoveryObserved)
                {
                    Require(weak.RoomTimedOut && weak.TransportReason == 0,
                        $"The relayed seat entered recovery before its application idle timeout. Relayed: {relayed}.");
                    idleRecoveryObserved = true;
                }
                if (healthy.State == ClientState.Failed || healthy.ActorId != 0 && healthy.State != ClientState.Active)
                    throw new InvalidOperationException($"The direct seat stopped after {elapsed.ElapsedMilliseconds} ms waiting for {description}. Direct: {direct}; relayed: {relayed}.");
                if (weak.State == ClientState.Failed || !recoveryExpected && weak.ActorId != 0 && weak.State != ClientState.Active)
                    throw new InvalidOperationException($"The relayed seat stopped unexpectedly after {elapsed.ElapsedMilliseconds} ms waiting for {description}. Direct: {direct}; relayed: {relayed}.");
                Thread.Sleep(3);
            }
        }
    }

    private readonly record struct ProgressProbe(int Position, ulong MoveSequence, ulong InputSequence, int Snapshots);

    private sealed class SeatObservations
    {
        private readonly GameClient _client;
        private readonly string _name;
        private readonly Dictionary<(uint Kind, int Phase), ulong> _eventTicks = [];
        private int _snapshotBaselines;
        private int _recordBaselines;
        private int _worldMarker = -1;
        private ulong _lastSnapshot;
        internal readonly Dictionary<ulong, ActionReceipt> Receipts = [];
        internal int Snapshots { get; private set; }
        internal ulong MaxGap { get; private set; }
        internal ulong LastSnapshotBaseline { get; private set; }
        internal ulong LastRecordBaseline { get; private set; }

        internal SeatObservations(GameClient client, string name)
        {
            _client = client;
            _name = name;
            client.AuthorityUpdated += Observe;
        }

        internal void Pump()
        {
            _client.Update(Forward);
            // Both spans are replaced by the next Update. Read each exactly once.
            foreach (var receipt in _client.Results)
                Require(Receipts.TryAdd(receipt.Sequence, receipt), $"{_name} received the same action result twice.");
            foreach (var notice in _client.Events)
            {
                Require(notice.Kind is Immediate or AfterRecords && notice.Value is 2 or 4 && !notice.Unreliable &&
                    notice.Payload.Span.SequenceEqual([(byte)notice.Value]), $"{_name} received an unexpected effect.");
                if (notice.Kind == AfterRecords)
                    Require(_client.RecordsTick >= notice.Tick && HasRecordMarker((byte)notice.Value),
                        $"{_name} received phase {notice.Value}'s dependent effect before committing its records.");
                Require(_eventTicks.TryAdd((notice.Kind, notice.Value), notice.Tick),
                    $"{_name} received phase {notice.Value}'s effect {notice.Kind} more than once.");
            }
        }

        internal bool HasBaseline(int count) => _client.State == ClientState.Active && _client.RecordsReady &&
            _snapshotBaselines == count && _recordBaselines == count;

        internal bool HasMarker(byte value) => _worldMarker == value && HasRecordMarker(value);

        internal bool HasRecordMarker(byte value) => _client.RecordsReady && _client.Records.TryGetValue(Marker, out var record) &&
            record.Span.SequenceEqual([value]);

        internal bool SawEvent(int phase) => _eventTicks.ContainsKey((Immediate, phase)) || _eventTicks.ContainsKey((AfterRecords, phase));

        internal bool HasEvents(ActionReceipt receipt, int phase) => _eventTicks.TryGetValue((Immediate, phase), out var immediate) &&
            _eventTicks.TryGetValue((AfterRecords, phase), out var dependent) && immediate == receipt.Tick && dependent == receipt.Tick;

        internal bool Sees(uint id) => TryActor(id, out _);

        internal ProgressProbe QueueProgressProbe()
        {
            Require(TryActor(_client.ActorId, out var local), $"{_name} did not see its own active actor.");
            Require(_client.TryQueueStepInput(_client.PredictedTick, [0x21], out var input), $"{_name} could not queue a step input.");
            return new(local.Position.X, _client.LastMoveAcknowledged, input, Snapshots);
        }

        internal bool Progressed(ProgressProbe start) => TryActor(_client.ActorId, out var local) && local.Position.X > start.Position &&
            _client.LastMoveAcknowledged > start.MoveSequence && _client.LastInputAcknowledged >= start.InputSequence &&
            Snapshots >= start.Snapshots + 2;

        private bool TryActor(uint id, out ActorState actor)
        {
            foreach (var visible in _client.LatestActors)
            {
                if (visible.Id != id)
                    continue;
                actor = visible;
                return true;
            }
            actor = default;
            return false;
        }

        private void Observe(AuthorityUpdate update)
        {
            if (update.Stream == AuthorityStream.Records)
            {
                if (update.Baseline)
                {
                    Require(_client.RecordsReady && _client.RecordsTick == update.Tick, $"{_name} exposed a partial record baseline.");
                    _recordBaselines++;
                    LastRecordBaseline = update.Tick;
                }
                return;
            }

            Require(_client.LatestTick == update.Tick && (Snapshots == 0 || update.Tick > _lastSnapshot),
                $"{_name} exposed a duplicate, stale or partial authority frame.");
            Require(TryActor(LargeActor, out var large) && large.Statuses.Length == StatusCount,
                $"{_name} applied an incomplete large actor at tick {update.Tick}.");
            var marker = large.Position.X / 100;
            Require(marker is 0 or 1 or 2 or 4 && large.Position.X == marker * 100 + 5 && large.Position.Z == 0,
                $"{_name} applied an invalid large actor position at tick {update.Tick}.");
            var statuses = large.Statuses.Span;
            for (var index = 0; index < statuses.Length; index++)
                if (statuses[index].Id != index + 1 || statuses[index].ExpiresAtTick != ulong.MaxValue)
                    throw new InvalidOperationException($"{_name} applied an invalid status {index + 1} in a large snapshot at tick {update.Tick}.");
            _worldMarker = marker;
            if (update.Baseline)
            {
                _snapshotBaselines++;
                LastSnapshotBaseline = update.Tick;
            }
            else
                MaxGap = Math.Max(MaxGap, update.Tick - _lastSnapshot);
            _lastSnapshot = update.Tick;
            Snapshots++;
        }

        public override string ToString() => $"{_client.State}, failure={_client.ServerFailure}, error={_client.Error}, " +
            $"roomTimedOut={_client.RoomTimedOut}, transportReason={_client.TransportReason}, attempts={_client.ReconnectAttempts}, " +
            $"tick={_client.LatestTick}, records={_client.RecordsTick}, marker={_worldMarker}, " +
            $"moveAck={_client.LastMoveAcknowledged}, inputAck={_client.LastInputAcknowledged}, snapshots={Snapshots}, " +
            $"received effects={_eventTicks.Count}";
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
