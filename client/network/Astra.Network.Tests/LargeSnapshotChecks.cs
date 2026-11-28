using System.Diagnostics;
using Astra.Network;
using Astra.Network.Wire;

internal static class LargeSnapshotChecks
{
    private const string Room = "large-snapshots";
    private const uint Trigger = 35, Npc = 100;
    private const int StatusCount = 2400;
    private const ulong SnapshotInterval = 6;

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true };
        using var first = new GameClient(options);
        using var second = new GameClient(options);
        var receipts = new Dictionary<ulong, ActionReceipt>();
        var appliedTicks = new HashSet<ulong>();
        var baselineCount = 0;
        first.AuthorityUpdated += update =>
        {
            if (update.Stream != AuthorityStream.Snapshot)
                return;
            Require(appliedTicks.Add(update.Tick) && first.LatestTick == update.Tick,
                "A snapshot was published twice or before its fields were committed.");
            if (update.Baseline)
            {
                VerifyLargeActor(first);
                baselineCount++;
            }
        };

        first.Connect(address, Room, "alice"u8);
        Until(() => first.State == ClientState.Active, "first reliable baseline");
        second.Connect(address, Room, "bob"u8);
        Until(() => second.State == ClientState.Active && HasActor(first, 2), "both seats in one complete large snapshot");
        Require(first.ActorId == 1 && second.ActorId == 2 && baselineCount == 1, "Unexpected initial seats or baseline.");
        VerifyLargeActor(first);
        VerifyLargeActor(second);

        var roomEpoch = first.Epoch;
        var resumeToken = first.CopyResumeToken();
        var departed = Send(1);
        Until(() => second.LatestTick >= departed.Tick + SnapshotInterval * 2, "independent snapshots while middle parts are lost");
        Require(first.LatestTick < departed.Tick && HasActor(first, 2) && HasActor(first, Npc) &&
            !HasActor(second, 1) && !HasActor(second, Npc),
            "An incomplete snapshot removed actors or the healthy client failed to update its AOI.");

        var heldTick = first.LatestTick;
        var heldMove = first.LastMoveAcknowledged;
        var heldInput = first.LastInputAcknowledged;
        Require(first.TryQueueStepInput(first.PredictedTick, [21], out var input), "Could not queue a fixed-step input.");
        var duringLoss = Send(2);
        Until(() => second.LatestTick >= duringLoss.Tick + SnapshotInterval * 2, "action result and later ticks during snapshot loss");
        Require(duringLoss.Payload.Span.SequenceEqual(new byte[] { (byte)input }) && first.LatestTick == heldTick &&
            first.LastInputAcknowledged == heldInput && first.LastMoveAcknowledged == heldMove && first.PendingStepInputs.Length == 1,
            "Lost fragments advanced the snapshot or acknowledgements, or the authority did not consume the input.");

        var release = Send(3);
        Until(() => first.LatestTick >= release.Tick, "the single reordered and duplicated snapshot");
        Require(!HasActor(first, 2) && first.LastInputAcknowledged == input && first.LastMoveAcknowledged > heldMove &&
            first.PendingStepInputs.IsEmpty, "The complete frame did not publish its full AOI and acknowledgements together.");
        VerifyLargeActor(first);

        var leave = Send(4);
        Until(() => first.LatestTick >= leave.Tick && HasActor(first, 2) && !HasActor(first, Npc),
            "the unfragmented view after leaving the large NPC's area");
        var reenter = Send(5);
        Until(() => first.LatestTick >= reenter.Tick && HasActor(first, Npc), "a fresh large view on reentry");
        Require(!HasActor(first, 2), "The new full snapshot retained an actor outside Alice's AOI.");
        VerifyLargeActor(first);

        var beforeResume = first.LatestTick;
        first.Disconnect();
        first.Reconnect();
        Until(() => first.State == ClientState.Active && baselineCount == 2, "same-seat resume with a reliable large baseline");
        Require(first.ActorId == 1 && first.Epoch == roomEpoch && first.CopyResumeToken().SequenceEqual(resumeToken) &&
            first.LatestTick > beforeResume && first.LastInputAcknowledged == input && !HasActor(first, 2),
            "Reconnection lost the seat, snapshot state or fixed-step acknowledgement.");
        var resumedBaseline = first.LatestTick;
        Until(() => first.LatestTick > resumedBaseline, "complete fragmented frames after resume");
        VerifyLargeActor(first);
        Console.WriteLine("GNS large snapshots verified: reliable baselines, atomic AOI and acknowledgements through loss, " +
            "reordered duplicated UDP parts and same-seat resume.");

        ActionReceipt Send(byte phase)
        {
            Require(first.TryQueueAction(Trigger, [phase], out var sequence), $"Could not queue phase {phase}.");
            Until(() => receipts.ContainsKey(sequence), $"reliable receipt for phase {phase}");
            var receipt = receipts[sequence];
            Require(receipt.Code == ResultCode.Applied, $"Phase {phase} was rejected: {receipt.Code}.");
            return receipt;
        }

        void Until(Func<bool> condition, string operation)
        {
            var timer = Stopwatch.StartNew();
            while (!condition())
            {
                if (timer.Elapsed > TimeSpan.FromSeconds(5))
                    throw new TimeoutException($"Timed out waiting for {operation}.");
                first.Update(new MoveDirection(1, 0));
                second.Update();
                if (first.State == ClientState.Failed || second.State == ClientState.Failed)
                    throw new InvalidOperationException($"GNS snapshot client failed: Alice={first.Error}, Bob={second.Error}.");
                foreach (var receipt in first.Results)
                    receipts[receipt.Sequence] = receipt;
                Thread.Sleep(3);
            }
        }
    }

    private static bool HasActor(GameClient client, uint id)
    {
        foreach (var actor in client.LatestActors)
            if (actor.Id == id)
                return true;
        return false;
    }

    private static void VerifyLargeActor(GameClient client)
    {
        foreach (var actor in client.LatestActors)
        {
            if (actor.Id != Npc)
                continue;
            var statuses = actor.Statuses.Span;
            Require(statuses.Length == StatusCount, $"Actor {Npc} lost statuses in a complete snapshot.");
            for (var i = 0; i < statuses.Length; i++)
                Require(statuses[i].Id == i + 1 && statuses[i].ExpiresAtTick == ulong.MaxValue,
                    $"Actor {Npc} status {i + 1} was missing or changed.");
            return;
        }
        throw new InvalidOperationException($"Actor {Npc} was absent from a complete large snapshot.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
