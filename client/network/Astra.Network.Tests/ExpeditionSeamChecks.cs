using System.Buffers.Binary;
using System.Text.Json;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static partial class ExplorationChecks
{
    private const int SeamX = 8000;
    private const int PursuitStopX = 8220;
    private sealed record SeamPlayer(string Username, string Password, string Name);

    internal static async Task RunSeamPursuitAsync(string host)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(32));
        var stop = timeout.Token;
        using var first = new BackendClient(host);
        using var second = new BackendClient(host);
        BackendClient[] apis = [first, second];
        var characters = new BackendCharacter[2];
        var players = JsonSerializer.Deserialize<SeamPlayer[]>(Console.ReadLine()!, new JsonSerializerOptions(JsonSerializerDefaults.Web))!;
        for (var i = 0; i < apis.Length; i++)
        {
            var player = players[i];
            await apis[i].LoginAsync(player.Username, player.Password, stop);
            characters[i] = i == 0 ? (await apis[i].CharactersAsync(stop)).Single()
                : await apis[i].CreateCharacterAsync(player.Name + " fighter", "seam-bravo", stop);
        }
        var forest = await first.CreateRoomAsync("Same-room guard pursuit", "expedition", false, stop);
        var grants = await Task.WhenAll(apis.Select((api, i) => api.ReserveAsync(forest.Id, characters[i].Id, stop)));
        Require(grants.All(grant => grant.Room.Id == forest.Id) && forest.Capacity == 2,
            "Both expedition seats must be reserved in the same test room.");

        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var playerA = Dial(first, grants[0]);
        using var playerB = Dial(second, grants[1]);
        GameClient[] clients = [playerA, playerB];
        var actors = new uint[2];
        var revisions = new uint[2];
        var baselineCount = new int[2];
        var eastTick = new ulong[2];
        var inputsAtCrossing = new ulong[2];
        var streaming = new int[2];
        var sent = new HashSet<ulong>[] { [], [] };
        var applied = new HashSet<ulong>[] { [], [] };
        var selfHits = new int[2];
        var publicDefeats = new List<Position>[] { [], [] };
        var stepThrough = new ulong[2];
        var directions = new MoveDirection[2];
        var monitoring = false;
        var finishAllowed = false;
        var guardMovedDuringPursuit = false;
        ulong epoch = 0;
        uint guardRevision = 0;
        Position originalGuard = default;

        for (var i = 0; i < clients.Length; i++)
        {
            var index = i;
            var client = clients[i];
            client.AuthorityUpdated += update =>
            {
                if (update.Stream != AuthorityStream.Snapshot)
                    return;
                if (update.Baseline)
                    baselineCount[index]++;
                if (!monitoring)
                    return;
                Require(!update.Baseline && client.Epoch == epoch && client.ActorId == actors[index],
                    $"Seat {index} received a new room baseline, epoch or actor mid-pursuit.");
                streaming[index]++;
                var self = Actor(client, actors[index]);
                Require(self is { Space: 0, Health: > 0 } && self.Value.MotionRevision == revisions[index],
                    $"Seat {index} jumped or changed its actor across the seam.");
                var peer = Actor(client, actors[1 - index]);
                Require(peer is { Space: 0, Health: > 0 } && peer.Value.MotionRevision == revisions[1 - index],
                    $"Seat {index} lost its nearby teammate at authority tick {update.Tick}.");
                if (self!.Value.Position.X >= SeamX && eastTick[index] == 0)
                {
                    eastTick[index] = update.Tick;
                    inputsAtCrossing[index] = update.ConsumedInputSequence;
                }
                Require(eastTick[index] == 0 || self.Value.Position.X >= SeamX,
                    $"Seat {index} moved back across the measured one-way crossing.");
                var guard = Actor(client, Guard);
                Require(guard is { Space: 0 } && guard.Value.MotionRevision == guardRevision &&
                    (finishAllowed || guard.Value.Health > 0),
                    $"Seat {index} lost the original living guard at authority tick {update.Tick}.");
                if (directions.Any(direction => direction.X > 0) && guard!.Value.Position != originalGuard)
                    guardMovedDuringPursuit = true;
            };
        }

        await Until(() => clients.All(c => c.State == ClientState.Active && c.RecordsReady && Actor(c, Guard) is { Health: > 0 }) &&
            clients.All(c => c.LatestTick > 12), "both real connections and their visible guard");
        epoch = playerA.Epoch;
        Require(epoch != 0 && playerB.Epoch == epoch && playerA.ActorId != playerB.ActorId,
            "Clients did not share the original authority epoch.");
        for (var i = 0; i < clients.Length; i++)
        {
            actors[i] = clients[i].ActorId;
            revisions[i] = Self(i).MotionRevision;
            Require(Self(i).Position.X < SeamX && SeesOnly(i, "west-marker"),
                $"Seat {i} did not start on the west side with the west AOI marker.");
        }
        var guardAtStart = Actor(playerA, Guard)!.Value;
        guardRevision = guardAtStart.MotionRevision;
        originalGuard = guardAtStart.Position;
        Require(originalGuard.X >= SeamX && Actor(playerB, Guard)?.Position == originalGuard,
            "Both west-side clients must initially see the same east-side guard.");
        monitoring = true;

        for (var i = 0; i < clients.Length; i++)
        {
            await Strike(i, "west-side melee");
            await ConfirmInputs(i, QueueInputs(i, 2), "before crossing");
            var previousMove = clients[i].LastMoveAcknowledged;
            var previousFrames = streaming.ToArray();
            directions[i] = new(1, 0);
            await Until(() => Self(i).Position.X >= SeamX - 220, $"seat {i} approaching the seam");
            directions[i] = default;
            await ReadyForStrike(i, "crossing melee");
            Require(Self(i).Position.X < SeamX, "The crossing melee must be sent from west of the seam.");
            var crossingStrike = SendStrike(i, "crossing melee");
            var previousInput = stepThrough[i];
            var through = QueueInputs(i, 20);
            directions[i] = new(1, 0);
            await Until(() => Self(i).Position.X >= PursuitStopX, $"seat {i} crossing X={SeamX}");
            directions[i] = default;
            await ConfirmInputs(i, through, "while crossing");
            await ConfirmStrike(i, crossingStrike, "crossing melee");
            Require(inputsAtCrossing[i] > previousInput && inputsAtCrossing[i] < through,
                $"Seat {i} did not consume the queued batch on both sides of the seam.");
            await Until(() => SeesOnly(i, "east-marker"), $"seat {i} changing its AOI");
            await ConfirmInputs(i, QueueInputs(i, 2), "after crossing");
            Require(eastTick[i] != 0 && clients[i].LastMoveAcknowledged > previousMove &&
                streaming.Select((count, seat) => count > previousFrames[seat]).All(value => value),
                $"Seat {i} did not advance in the same authority while crossing.");
            if (i == 0)
                Require(eastTick[1] == 0 && Self(1).Position.X < SeamX && SeesOnly(1, "west-marker"),
                    "The second seat crossed early or acquired the first seat's AOI.");
            await Strike(i, "east-side melee");
        }
        Require(eastTick[0] < eastTick[1] && guardMovedDuringPursuit && clients.All(c => Actor(c, Guard) is { Health: > 0 }),
            "The two verified crossings did not pursue a single active guard in sequence.");

        finishAllowed = true;
        for (var hit = 0; hit < 8 && Actor(playerA, Guard) is { Health: > 0 }; hit++)
            await Strike(hit % 2, "finish the pursued guard");
        await Until(() => clients.All(c => Actor(c, Guard) is { Health: 0 }) && publicDefeats.All(events => events.Count == 1),
            "one public guard defeat for both seats");
        Require(publicDefeats[0][0] == publicDefeats[1][0] && publicDefeats[0][0].X >= SeamX,
            "The death did not occur past the seam at one shared authoritative position.");
        Require(baselineCount.All(count => count == 1) && clients.All(c => c.Epoch == epoch) &&
            sent.Select((sequences, i) => sequences.SetEquals(applied[i])).All(value => value),
            "A room connection, action confirmation or original epoch was lost.");

        var drops = new BackendLoot[2];
        for (var i = 0; i < clients.Length; i++)
        {
            drops[i] = await FindDrop(apis[i], forest.Id, characters[i].Id, playerA, playerB, stop);
            Require(drops[i].Position == publicDefeats[i][0], "The private drop moved away from the witnessed guard defeat.");
            Require(At(clients[i], drops[i].Position, 1500),
                "The measured route must finish both contributors inside pickup range.");
        }
        Require(drops[0].Id != drops[1].Id, "Contributors unexpectedly shared one drop.");
        await ExpectCode("not_found", () => second.PickUpAsync(forest.Id, characters[1].Id, drops[0].Id, stop));
        for (var i = 0; i < clients.Length; i++)
        {
            var take = await apis[i].PickUpAsync(forest.Id, characters[i].Id, drops[i].Id, stop);
            var retry = await apis[i].PickUpAsync(forest.Id, characters[i].Id, drops[i].Id, stop);
            var bag = await apis[i].InventoryAsync(characters[i].Id, stop);
            var rest = await apis[i].ExplorationAsync(forest.Id, characters[i].Id, stop);
            Require(take == retry && take.Progress == new BackendProgress(2, 100) &&
                bag.Items is [{ Key: "seam-mark", Quantity: 1 }] && rest.Drops.Length == 0,
                $"Seat {i} did not settle one personal drop exactly once.");
        }
        var stillHere = await first.RoomAsync(forest.Id, stop);
        Require(stillHere.Id == forest.Id && stillHere.Node.Id == forest.Node.Id && stillHere.Connected == 2,
            "The original room did not retain both players throughout the test.");
        Console.WriteLine($"AOI_SEAM_PASS {forest.Id} {characters[0].Id} {characters[1].Id}");
        Console.WriteLine($"X={SeamX} crossed at authority ticks {eastTick[0]}, {eastTick[1]} in epoch {epoch}; " +
            $"{applied.Sum(receipts => receipts.Count)} melee receipts and {stepThrough.Sum(value => (long)value)} fixed-step inputs confirmed.");

        ActorState Self(int index) => Actor(clients[index], clients[index].ActorId)!.Value;

        bool SeesOnly(int index, string marker) =>
            clients[index].ReadVisiblePortals() is [{ Key: var actual }] && actual == marker;

        ulong QueueInputs(int index, int count)
        {
            for (var i = 0; i < count; i++)
            {
                Require(clients[index].TryQueueStepInput(++stepThrough[index], [], out var sequence) &&
                    sequence == stepThrough[index], $"Seat {index} did not queue fixed-step input {stepThrough[index]}.");
            }
            return stepThrough[index];
        }

        async Task ConfirmInputs(int index, ulong through, string phase) =>
            await Until(() => clients[index].LastInputAcknowledged == through && clients[index].PendingStepInputs.IsEmpty,
                $"seat {index} consuming all {through} input samples {phase}");

        async Task Strike(int index, string phase)
        {
            await ReadyForStrike(index, phase);
            await ConfirmStrike(index, SendStrike(index, phase), phase);
        }

        Task ReadyForStrike(int index, string phase) =>
            Until(() => Self(index) is { AttackImpactTick: 0 } fighter && fighter.AttackReadyTick <= clients[index].LatestTick,
                $"seat {index} attack ready for {phase}");

        (ulong Sequence, int Hits, int Health) SendStrike(int index, string phase)
        {
            var payload = new byte[8];
            BinaryPrimitives.WriteUInt32LittleEndian(payload, Self(index).MotionRevision);
            BinaryPrimitives.WriteUInt32LittleEndian(payload.AsSpan(4), Guard);
            Require(clients[index].TryQueueAction(1, payload, out var sequence) && sent[index].Add(sequence),
                $"Seat {index} could not queue {phase}.");
            return (sequence, selfHits[index], Actor(clients[index], Guard)!.Value.Health);
        }

        Task ConfirmStrike(int index, (ulong Sequence, int Hits, int Health) strike, string phase) =>
            Until(() => applied[index].Contains(strike.Sequence) && selfHits[index] == strike.Hits + 1 &&
                clients.All(c => Actor(c, Guard) is { } guard && guard.Health < strike.Health),
                $"seat {index} confirming {phase} (sequence {strike.Sequence})");

        async Task Until(Func<bool> predicate, string phase)
        {
            using var limit = CancellationTokenSource.CreateLinkedTokenSource(stop);
            limit.CancelAfter(TimeSpan.FromSeconds(5));
            try
            {
                while (!predicate())
                {
                    for (var i = 0; i < clients.Length; i++)
                    {
                        var client = clients[i];
                        client.Update(directions[i]);
                        Require(client.State is not (ClientState.Failed or ClientState.Disconnected),
                            $"Seat {i} lost its live GNS connection: {client.Error} ({client.TransportReason}).");
                        ReadOutput(i, client);
                    }
                    await Task.Delay(8, limit.Token);
                }
            }
            catch (OperationCanceledException) when (limit.IsCancellationRequested)
            {
                throw new TimeoutException($"Seam pursuit timed out: {phase}; " + string.Join(" / ",
                    clients.Select((c, i) => $"seat {i}, {c.State}, tick {c.LatestTick}, x {Actor(c, c.ActorId)?.Position.X}, " +
                        $"guard {Actor(c, Guard)?.Position} health {Actor(c, Guard)?.Health}, inputs {c.LastInputAcknowledged}")));
            }
        }

        void ReadOutput(int index, GameClient client)
        {
            foreach (var receipt in client.Results)
                Require(sent[index].Contains(receipt.Sequence) && receipt.Code == ResultCode.Applied && applied[index].Add(receipt.Sequence),
                    $"Seat {index} received unexpected action result {receipt}.");
            foreach (var notice in client.Events)
            {
                if (notice.Target != Guard)
                    continue;
                if (notice.Kind == 2 && notice.Source == client.ActorId && notice.Value > 0)
                    selfHits[index]++;
                if (notice.Kind == 4)
                {
                    Require(notice.Payload.Length == 8, "The public defeat did not contain the two position coordinates.");
                    publicDefeats[index].Add(new Position(BinaryPrimitives.ReadInt32LittleEndian(notice.Payload.Span),
                        BinaryPrimitives.ReadInt32LittleEndian(notice.Payload.Span[4..])));
                }
            }
        }
    }
}
