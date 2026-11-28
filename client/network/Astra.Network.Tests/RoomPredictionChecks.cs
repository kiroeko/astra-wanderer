using System.Diagnostics;
using Astra.Network;
using Astra.Network.Wire;
using PredictionOrigin = Astra.Network.PredictionOrigin;

internal static class RoomPredictionChecks
{
    private const string Room = "room-predictions";
    private const uint Trigger = 36, Effect = 71;
    private const ulong SnapshotInterval = 3;

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true };
        using var first = new GameClient(options);
        using var second = new GameClient(options);
        var alice = new Observer(first);
        var bob = new Observer(second);
        first.Connect(address, Room, "alice"u8);
        Until(() => first.State == ClientState.Active, "Alice's admission");
        second.Connect(address, Room, "bob"u8);
        Until(() => second.State == ClientState.Active && first.LatestActors.Length == 2, "both seats' initial views");
        Require(first.ActorId == 1 && second.ActorId == 2, "The test seats were admitted out of order.");

        var a0 = Queue(alice, 1);
        var b0 = Queue(bob, 1);
        Require(a0.Sequence == 1 && b0.Sequence == 1 && a0 != b0, "Expected the same action sequence on distinct seats.");
        var a1 = a0 with { Ordinal = 1 };
        var aliceFirst = alice.Predict(a0);
        var aliceSecond = alice.Predict(a1);
        var bobFirst = bob.Predict(b0);
        Require(aliceFirst != aliceSecond, "Two outputs from one action shared a render handle.");
        Require(!first.TryPredictSpawn(a0.Stream, a0.Sequence, a0.Ordinal, out var repeat) && repeat == aliceFirst &&
            !first.TryPredictEffect(a0.Stream, a0.Sequence, a0.Ordinal), "A repeated local request created a second presentation.");

        Until(() => alice.ActorFor(a0) != 0 && alice.ActorFor(a1) != 0 && alice.ActorFor(b0) != 0 &&
            alice.Received(a0) == 1 && alice.Received(a1) == 1 && alice.Received(b0) == 1 &&
            bob.Received(a0) == 1 && bob.Received(a1) == 1 && bob.Received(b0) == 1 &&
            bob.Receipts.TryGetValue(b0.Sequence, out var receipt) && first.LatestTick > receipt.Tick + SnapshotInterval,
            "Alice's authority output and Bob's earlier receipt");
        var aliceActor = alice.ActorFor(a0);
        var aliceOtherActor = alice.ActorFor(a1);
        var bobActor = alice.ActorFor(b0);
        Require(!alice.Receipts.ContainsKey(a0.Sequence) && alice.Matched(aliceActor, aliceFirst) &&
            alice.Matched(aliceOtherActor, aliceSecond) && !first.TryGetPredictedSpawn(bobActor, out _),
            "Alice's authority output did not reconcile before her receipt, or a remote seat reused her handle.");
        Require(bob.Receipts[b0.Sequence].Code == ResultCode.Applied && bob.ActorFor(b0) == 0 &&
            bob.HasSpawn(bobFirst, PredictionOutputStatus.Pending) && !bob.HasSpawn(bobFirst, PredictionOutputStatus.Confirmed) &&
            bob.EffectAfterReceipt.Contains(b0), "Bob's action receipt either settled a missing entity or arrived after its effect.");
        Require(alice.Shown(a0) == 0 && alice.Shown(a1) == 0 && alice.Shown(b0) == 1 &&
            bob.Shown(a0) == 1 && bob.Shown(a1) == 1 && bob.Shown(b0) == 0 &&
            alice.HasEffect(a0, PredictionOutputStatus.Confirmed) && alice.HasEffect(a1, PredictionOutputStatus.Confirmed) &&
            alice.RecordReadyForEffect.Contains(a1), "Local/remote effect de-duplication or record-gate ordering was incorrect.");

        var probeReplay = false;
        var replayCallbacks = 0;
        var replay = new RollbackBuffer<ulong, ulong>(8, (_, input, _) =>
        {
            if (probeReplay && input == a0.Sequence)
            {
                replayCallbacks++;
                // A new ordinal is eligible while the action is still pending. Replay must suppress it.
                Require(!first.TryPredictEffect(a0.Stream, input, 9) && !first.TryPredictSpawn(a0.Stream, input, 9, out _),
                    "The replay callback created a previously unseen presentation.");
            }
            return input;
        });
        replay.Reset(1, 0);
        replay.Step(0);
        replay.Step(a0.Sequence);
        probeReplay = true;
        Require(replay.Reconcile(2, 0).Outcome == RollbackOutcome.Replayed && replayCallbacks == 1 && replay.State == a0.Sequence &&
            !first.TryPredictEffect(a0.Stream, replay.State, a0.Ordinal) &&
            !first.TryPredictSpawn(a0.Stream, replay.State, a0.Ordinal, out var replayed) && replayed == aliceFirst,
            "Replayed deterministic input created a second local presentation.");

        var released = Queue(alice, 2);
        Until(() => alice.Receipts.ContainsKey(a0.Sequence) && alice.Receipts.ContainsKey(released.Sequence) &&
            bob.Matched(bobActor, bobFirst) && alice.Received(a0) == 2 && bob.Received(a0) == 2,
            "the held receipt, Bob's matching snapshot and a repeated authority effect");
        Require(alice.Receipts[a0.Sequence].Code == ResultCode.Applied && alice.Matched(aliceActor, aliceFirst) &&
            !second.TryGetPredictedSpawn(aliceActor, out _) && alice.Shown(a0) == 0 && bob.Shown(a0) == 1 &&
            alice.Spawns.Count(change => change.Handle == aliceFirst && change.Status == PredictionOutputStatus.Confirmed) == 1,
            "A late receipt or repeated authority effect re-presented the same output.");

        Require(first.TryQueueStepInput(first.PredictedTick, [21], out var stepSequence) && stepSequence == a0.Sequence,
            "The first fixed-step input did not share the action's numeric sequence.");
        var step = a0 with { Stream = PredictionStream.Step, Sequence = stepSequence };
        var stepHandle = alice.Predict(step);
        Require(stepHandle != aliceFirst, "Action and fixed-step identifiers collided.");
        Until(() => first.LastInputAcknowledged == stepSequence && alice.Matched(alice.ActorFor(step), stepHandle) &&
            alice.Received(step) == 1 && bob.Received(step) == 1, "fixed-step entity and effect beside live action outputs");
        Require(alice.Matched(aliceActor, aliceFirst) && alice.Shown(step) == 0 && bob.Shown(step) == 1 &&
            alice.HasEffect(step, PredictionOutputStatus.Confirmed), "Step provenance did not separate matching or presentation.");

        var rejected = Queue(alice, 3);
        var rejectedHandle = alice.Predict(rejected);
        Until(() => alice.Receipts.ContainsKey(rejected.Sequence) && alice.HasSpawn(rejectedHandle, PredictionOutputStatus.Rejected) &&
            alice.HasEffect(rejected, PredictionOutputStatus.Rejected), "explicit action rejection");
        Require(alice.Receipts[rejected.Sequence].Code == ResultCode.Rejected && alice.ActorFor(rejected) == 0 &&
            alice.Received(rejected) == 0 && !first.TryPredictEffect(rejected.Stream, rejected.Sequence, rejected.Ordinal),
            "A rejected output became authoritative or replayed a local visual.");

        var remove = Queue(alice, 4);
        Until(() => alice.Receipts.ContainsKey(remove.Sequence) && alice.HasSpawn(aliceFirst, PredictionOutputStatus.Removed),
            "the full snapshot that removes a confirmed entity");
        Require(alice.ActorFor(a0) == 0 && !first.TryGetPredictedSpawn(aliceActor, out _) &&
            alice.Matched(aliceOtherActor, aliceSecond) && alice.Matched(alice.ActorFor(step), stepHandle),
            "Removing one output removed its sibling or retained its old actor mapping.");

        var resumed = Queue(alice, 5);
        var resumeHandle = alice.PredictSpawn(resumed);
        Until(() => bob.ActorFor(resumed) != 0 && bob.FirstObservedAt(resumed) > SnapshotInterval &&
            bob.Client.LatestTick > bob.FirstObservedAt(resumed) + SnapshotInterval, "Bob's view while Alice's result and snapshot are withheld");
        Require(!alice.Receipts.ContainsKey(resumed.Sequence) && alice.ActorFor(resumed) == 0 &&
            !alice.HasSpawn(resumeHandle, PredictionOutputStatus.Confirmed), "Alice received authority before the resume test.");
        var resumeActor = bob.ActorFor(resumed);
        var epoch = first.Epoch;
        var token = first.CopyResumeToken();
        first.Disconnect();
        first.Reconnect();
        Until(() => first.State == ClientState.Active && alice.Baselines == 2 && alice.Matched(resumeActor, resumeHandle),
            "the same-seat baseline establishing a pending entity");
        Require(first.ActorId == 1 && first.Epoch == epoch && first.CopyResumeToken().SequenceEqual(token) &&
            alice.Spawns.Count(change => change.Handle == resumeHandle && change.Status == PredictionOutputStatus.Confirmed) == 1,
            "Same-seat recovery changed the render handle or confirmed the same entity twice.");
        var repeatAfterResume = Queue(alice, 6);
        Until(() => alice.Receipts.ContainsKey(repeatAfterResume.Sequence) && alice.Received(a0) == 3 && bob.Received(a0) == 3,
            "a repeated effect after same-seat resume");
        Require(alice.Shown(a0) == 0 && bob.Shown(a0) == 1 && alice.Matched(resumeActor, resumeHandle),
            "Same-seat recovery forgot presentation de-duplication or its restored entity.");
        Console.WriteLine("GNS room predictions verified: exact seat, sequence, stream and ordinal matching, " +
            "both receipt orderings, presentation replay de-duplication, rejection, removal and same-seat baseline.");

        void Until(Func<bool> condition, string operation)
        {
            var timer = Stopwatch.StartNew();
            while (!condition())
            {
                if (timer.Elapsed > TimeSpan.FromSeconds(5))
                    throw new TimeoutException($"Timed out waiting for {operation}.");
                alice.Pump();
                bob.Pump();
                Require(first.State != ClientState.Failed && second.State != ClientState.Failed,
                    $"GNS prediction client failed: Alice={first.Error}, Bob={second.Error}.");
                Thread.Sleep(3);
            }
        }
    }

    private static PredictionOrigin Queue(Observer player, byte phase)
    {
        Require(player.Client.TryQueueAction(Trigger, [phase], out var sequence), $"Unable to queue prediction phase {phase}.");
        return new(player.Client.ActorId, PredictionStream.Action, sequence, 0);
    }

    private sealed class Observer
    {
        private readonly Dictionary<PredictionOrigin, int> _received = [];
        private readonly Dictionary<PredictionOrigin, int> _shown = [];
        private readonly Dictionary<PredictionOrigin, ulong> _firstSnapshot = [];
        private readonly List<EffectPrediction> _effects = [];
        internal readonly List<SpawnPrediction> Spawns = [];
        internal readonly Dictionary<ulong, ActionReceipt> Receipts = [];
        internal readonly HashSet<PredictionOrigin> EffectAfterReceipt = [];
        internal readonly HashSet<PredictionOrigin> RecordReadyForEffect = [];
        internal GameClient Client { get; }
        internal int Baselines { get; private set; }

        internal Observer(GameClient client)
        {
            Client = client;
            client.PredictedSpawnChanged += Spawns.Add;
            client.PredictedEffectChanged += change =>
            {
                _effects.Add(change);
                if (change.Status != PredictionOutputStatus.Confirmed)
                    return;
                foreach (var receipt in client.Results)
                    Receipts.TryAdd(receipt.Sequence, receipt);
                if (change.Origin.Stream == PredictionStream.Action && Receipts.ContainsKey(change.Origin.Sequence))
                    EffectAfterReceipt.Add(change.Origin);
                if (client.RecordsReady && client.Records.ContainsKey(new RoomRecordKey("predictions", "stamp")))
                    RecordReadyForEffect.Add(change.Origin);
            };
            client.AuthorityUpdated += update =>
            {
                if (update.Stream == AuthorityStream.Snapshot && update.Baseline)
                    Baselines++;
            };
        }

        internal ulong Predict(PredictionOrigin origin)
        {
            var handle = PredictSpawn(origin);
            Require(Client.TryPredictEffect(origin.Stream, origin.Sequence, origin.Ordinal), $"Could not predict effect for {origin}.");
            return handle;
        }

        internal ulong PredictSpawn(PredictionOrigin origin)
        {
            Require(Client.TryPredictSpawn(origin.Stream, origin.Sequence, origin.Ordinal, out var handle) && handle != 0,
                $"Could not predict spawn for {origin}.");
            return handle;
        }

        internal void Pump()
        {
            Client.Update();
            foreach (var receipt in Client.Results)
                Receipts.TryAdd(receipt.Sequence, receipt);
            foreach (var actor in Client.LatestActors)
                if (actor.Origin is { } origin)
                    _firstSnapshot.TryAdd(origin, Client.LatestTick);
            Count(Client.Events, _received);
            Count(Client.PresentationEvents, _shown);
        }

        private static void Count(ReadOnlySpan<WorldNotice> notices, Dictionary<PredictionOrigin, int> counts)
        {
            foreach (var notice in notices)
                if (notice.Kind == Effect && notice.Origin is { } origin)
                    counts[origin] = counts.GetValueOrDefault(origin) + 1;
        }

        internal int Received(PredictionOrigin origin) => _received.GetValueOrDefault(origin);
        internal int Shown(PredictionOrigin origin) => _shown.GetValueOrDefault(origin);
        internal ulong FirstObservedAt(PredictionOrigin origin) => _firstSnapshot.GetValueOrDefault(origin);
        internal bool HasEffect(PredictionOrigin origin, PredictionOutputStatus status) =>
            _effects.Any(change => change.Origin == origin && change.Status == status);
        internal bool HasSpawn(ulong handle, PredictionOutputStatus status) =>
            Spawns.Any(change => change.Handle == handle && change.Status == status);
        internal bool Matched(uint actor, ulong handle) => actor != 0 && Client.TryGetPredictedSpawn(actor, out var found) && found == handle;

        internal uint ActorFor(PredictionOrigin origin)
        {
            foreach (var actor in Client.LatestActors)
                if (actor.Origin == origin)
                    return actor.Id;
            return 0;
        }
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
