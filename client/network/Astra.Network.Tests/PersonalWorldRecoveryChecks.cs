using System.Buffers.Binary;
using System.Net;
using System.Text.Json;
using Astra.Network;
using Astra.Network.Wire;

internal static class PersonalWorldRecoveryChecks
{
    private const uint CriticalGuard = 1u << 31;
    private const uint OrdinaryGuard = CriticalGuard + 1;
    private const string Beacon = "survey-beacon";
    private const string Prize = "rally-mark";
    private const string Supply = "rally-supply";

    private sealed record Account(string Username, string Password, string Character);
    private sealed record Fixture(string Origin, string Source, string Survivor, Account[] Players, Account Outsider, bool ResumeAuthority = false);

    internal static async Task RunAsync()
    {
        var fixture = JsonSerializer.Deserialize<Fixture>(Console.ReadLine()!, new JsonSerializerOptions(JsonSerializerDefaults.Web))!;
        var accounts = fixture.Players;
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(90));
        var stop = timeout.Token;
        var apis = accounts.Select(_ => new BackendClient(fixture.Origin)).ToArray();
        var seats = new GameClient[accounts.Length];
        var mechanisms = new StateGraphBinding<WorldObjectsGraphMechanism>[accounts.Length];
        var directions = new MoveDirection[accounts.Length];
        using var outsider = new BackendClient(fixture.Origin);
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        try
        {
            for (var i = 0; i < accounts.Length; i++)
                await apis[i].LoginAsync(accounts[i].Username, accounts[i].Password, stop);
            await outsider.LoginAsync(fixture.Outsider.Username, fixture.Outsider.Password, stop);

            var original = new BackendGrant[accounts.Length];
            var first = original[0] = await apis[0].OpenPersonalWorldAsync("expedition", accounts[0].Character, stop);
            var world = first.Room.WorldId!;
            var room = first.Room.Id;
            Require(world is { Length: > 0 } && first.Room.Capacity == accounts.Length && first.Room.Node.Id == fixture.Source &&
                first.Map is not null && !first.Room.Node.DirectIp, "Expected the signed source world with the configured seats.");
            Require((await apis[0].PersonalWorldsAsync(stop)).Any(value => value.WorldId == world && value.CanEdit),
                "The owner's world is missing from the authorized list.");
            await ExpectDenied(() => outsider.VisitPersonalWorldAsync(world, fixture.Outsider.Character, stop));
            Require((await outsider.PersonalWorldsAsync(stop)).All(value => value.WorldId != world), "A stranger discovered the world.");

            for (var i = 1; i < accounts.Length; i++)
            {
                await apis[0].SetPersonalWorldVisitorAsync(world, apis[i].Session!.Id, canEdit: false, stop);
                original[i] = await apis[i].VisitPersonalWorldAsync(world, accounts[i].Character, stop);
            }
            Require(original.All(value => value.Room.Id == room && value.Room.WorldId == world), "Visitors split across source rooms.");
            await apis[0].SetPersonalWorldVisitorAsync(world, outsider.Session!.Id, canEdit: false, stop);
            try
            {
                await outsider.VisitPersonalWorldAsync(world, fixture.Outsider.Character, stop);
                throw new InvalidOperationException("An extra visitor received a ticket past the configured capacity.");
            }
            catch (BackendException error) when (error.Code == "room_full") { }
            await apis[0].RevokePersonalWorldVisitorAsync(world, outsider.Session!.Id, stop);
            await apis[0].PrepareUdpAsync(first.Room.Node, stop);
            for (var i = 0; i < seats.Length; i++)
            {
                var grant = original[i];
                var api = apis[i];
                seats[i] = Dial(api, grant, out mechanisms[i], fixture.ResumeAuthority ? token => ResolveSeatAsync(api, grant, token) : null);
            }
            await Until(() => seats.All(seat => seat.State == ClientState.Active && seat.RecordsReady &&
                Actor(seat, CriticalGuard) is { Health: > 0 } && Actor(seat, OrdinaryGuard) is { Health: > 0 }) &&
                mechanisms.All(view => view.ReadVisibleWorldObjects() is [{ Key: Beacon, Active: false }]),
                "all admitted signed seats and the inactive beacon");
            Require(seats.Select(seat => seat.ActorId).Distinct().Count() == accounts.Length && seats.All(seat => seat.Epoch == seats[0].Epoch),
                "The original world has conflicting seats or authority epochs.");
            await GatherAtCamp();

            const int approachCount = 2;
            await Until(() =>
            {
                for (var i = 0; i < approachCount; i++)
                {
                    var position = Actor(seats[i], seats[i].ActorId)!.Value.Position;
                    directions[i] = new(0, Math.Abs(position.Z + 2_000) <= 120 ? 0 : -Math.Sign(position.Z + 2_000));
                }
                return directions.Take(approachCount).All(direction => direction == default);
            }, "the owner and readonly visitor approaching the owner chest");
            foreach (var seat in seats.Take(approachCount))
                seat.Update(default);
            var ownerView = await apis[0].ExplorationAsync(room, accounts[0].Character, stop);
            var guestView = await apis[1].ExplorationAsync(room, accounts[1].Character, stop);
            Require(ownerView.Nodes is [{ Key: Supply, Ready: true, Generation: 1 }] && guestView.Nodes.All(node => node.Key != Supply),
                "The chest did not appear exclusively for the owner.");
            await ExpectDenied(() => apis[1].ClaimCollectionAsync(room, accounts[1].Character, Supply, 1, stop));
            var supply = await apis[0].ClaimCollectionAsync(room, accounts[0].Character, Supply, 1, stop);
            Require(supply.Item is { Key: Supply, Quantity: 1 }, "The owner did not receive the chest award.");
            await GatherAtCamp();

            await ExpectDenied(() => apis[1].ActivateWorldObjectAsync(room, accounts[1].Character, Beacon, "readonly", stop));
            await apis[0].SetPersonalWorldVisitorAsync(world, apis[1].Session!.Id, canEdit: true, stop);
            var activeChanges = new int[mechanisms.Length];
            var observers = mechanisms.Select((view, index) =>
            {
                var beacon = view.Roots.Values.Single();
                return beacon.WatchActive((_, change) =>
                {
                    Require(change.Kind == StateGraphChangeKind.Updated && beacon.Active,
                        "A field watcher ran before the active value was committed.");
                    activeChanges[index]++;
                });
            }).ToArray();
            var activation = await apis[1].ActivateWorldObjectAsync(room, accounts[1].Character, Beacon, "activate-rally-beacon", stop);
            Require(activation is { Active: true, Revision: > 0 } && activation.WorldId == world && activation.ObjectKey == Beacon,
                "The editable guest's world mutation did not return a persisted receipt.");
            Require(activation == await apis[1].ActivateWorldObjectAsync(room, accounts[1].Character, Beacon, "activate-rally-beacon", stop),
                "A pending guest request did not recover its original receipt.");
            await Until(() => mechanisms.All(view => view.ReadVisibleWorldObjects() is [{ Key: Beacon, Active: true }]),
                "all seats observing the activated beacon");
            foreach (var observer in observers)
                observer.Dispose();
            Require(activeChanges.All(count => count == 1), "The generated active watcher did not receive exactly one committed change per seat.");

            var ordinaryHealth = Actor(seats[0], OrdinaryGuard)!.Value.Health;
            for (var i = 0; i < seats.Length; i++)
                await Strike(i, CriticalGuard);
            for (var hit = 0; hit < 12 && Actor(seats[0], CriticalGuard) is { Health: > 0 }; hit++)
                await Strike(0, CriticalGuard);
            await Until(() => seats.All(seat => Actor(seat, CriticalGuard) is { Health: 0 }), "the completed critical encounter");
            await Strike(0, OrdinaryGuard);
            Require(Actor(seats[0], OrdinaryGuard) is { Health: > 0 } ordinary && ordinary.Health < ordinaryHealth,
                "The ordinary guard was not alive and wounded at the crash boundary.");

            var drops = new BackendLoot[accounts.Length];
            for (var i = 0; i < accounts.Length; i++)
            {
                var status = await apis[i].ExplorationAsync(room, accounts[i].Character, stop);
                Require(status.Drops is [{ Item.Key: Prize }], $"Seat {i + 1} did not receive one personal drop from the critical guard.");
                drops[i] = status.Drops[0];
            }
            var firstPickup = await apis[0].PickUpAsync(room, accounts[0].Character, drops[0].Id, stop);
            Require(drops.Select(value => value.Id).Distinct().Count() == accounts.Length, "The personal drops share a claim identifier.");

            directions[0] = new(0, -1);
            await Until(() => Actor(seats[0], seats[0].ActorId) is { Position.Z: < -500 }, "moving the owner away from the safe camp");
            directions[0] = default;
            var movementTick = seats[0].LatestTick;
            await Until(() => seats[0].LatestTick >= movementTick + 12, "committing the owner's stop before the crash");
            var oldEpoch = seats[0].Epoch;
            var oldActorIds = seats.Select(seat => seat.ActorId).ToArray();
            var woundedGuard = Actor(seats[0], OrdinaryGuard)!.Value.Health;
            var savedPosition = Actor(seats[0], seats[0].ActorId)!.Value.Position;
            var through = fixture.ResumeAuthority ? $" {seats[0].LatestTick}" : "";
            Console.WriteLine($"PERSONAL_WORLD_BEFORE_CRASH {world} {room} {oldEpoch}{through}");
            Require(await Console.In.ReadLineAsync(stop) == "RECOVER", "Expected the source-host crash signal.");

            BackendRoom replacement;
            if (fixture.ResumeAuthority)
            {
                var generation = first.AuthorityGeneration;
                Require(generation is { Length: > 0 }, "The source did not issue a recoverable room grant.");
                // The fixture runs all players in one process and GNS has one process-wide certificate.
                // Keep the SDK seats and their tokens, then renew the shared socket identity once.
                foreach (var seat in seats)
                    seat.Disconnect();
                GameClient.ResetUdpCredentials();
                var location = await WaitForReplacementEndpointAsync(room);
                await apis[0].PrepareUdpAsync(location.Node, stop);
                foreach (var seat in seats)
                    seat.Reconnect();
                await Until(() => seats.All(seat => seat.State == ClientState.Active && seat.RecordsReady &&
                    seat.TraceRoom.AuthorityGeneration != generation), "reconnecting all original signed seats", seconds: 40);
                Require(location.Node.Id == fixture.Survivor && location.Node.UdpIdentity != first.Room.Node.UdpIdentity,
                    "The original room did not move to the survivor's signed endpoint.");
                replacement = first.Room with { Node = location.Node };
                Require(seats.Select(seat => seat.ActorId).SequenceEqual(oldActorIds) && seats.All(seat =>
                    seat.Epoch == oldEpoch && seat.TraceRoom.Room == room &&
                    seat.TraceRoom.AuthorityGeneration == location.AuthorityGeneration && Actor(seat, OrdinaryGuard)?.Health == woundedGuard &&
                    Actor(seat, CriticalGuard) is null or { Health: 0 }) &&
                    Actor(seats[0], oldActorIds[0])?.Position == savedPosition && mechanisms.All(view =>
                        view.ReadVisibleWorldObjects() is [{ Key: Beacon, Active: true }]),
                    "Same-room recovery changed a seat, player position, guard health, or the committed mechanism view.");
            }
            else
            {
                await Until(() => seats.All(seat => seat.State is ClientState.Disconnected or ClientState.Failed),
                    "detecting the real source transport failure", allowDisconnected: true, seconds: 16);
                for (var i = 0; i < seats.Length; i++)
                {
                    mechanisms[i].Dispose();
                    seats[i].Dispose();
                }

                var replacements = await Task.WhenAll(apis.Select((api, i) => api.WaitForPersonalWorldRecoveryAsync(original[i], TimeSpan.FromSeconds(35), stop)));
                replacement = replacements[0].Room;
                Require(replacement.Id != room && replacement.Node.Id == fixture.Survivor && replacement.Node.UdpIdentity != first.Room.Node.UdpIdentity &&
                    replacements.All(value => value.Room.Id == replacement.Id && value.Room.WorldId == world),
                    "The original members did not regroup on a single new signed authority.");
                await apis[0].PrepareUdpAsync(replacement.Node, stop);
                for (var i = 0; i < seats.Length; i++)
                    seats[i] = Dial(apis[i], replacements[i], out mechanisms[i]);
                await Until(() => seats.All(seat => seat.State == ClientState.Active && seat.RecordsReady &&
                    Actor(seat, OrdinaryGuard)?.Health == ordinaryHealth) && mechanisms.All(view =>
                    view.ReadVisibleWorldObjects() is [{ Key: Beacon, Active: true }]),
                    "an active beacon, fresh ordinary guard and all seats in the replacement world");
                Require(seats.All(seat => seat.Epoch == seats[0].Epoch && seat.Epoch != oldEpoch && Actor(seat, CriticalGuard) is null) &&
                    seats.Select(seat => seat.ActorId).Distinct().Count() == seats.Length &&
                    Actor(seats[0], seats[0].ActorId) is { Position.Z: >= -400 },
                    "The replacement did not rally safely, reset ordinary combat, or suppress the completed guard.");
            }
            await ExpectDenied(() => outsider.RecoverPersonalWorldAsync(world, room, fixture.Outsider.Character, stop));
            Console.WriteLine("PERSONAL_WORLD_RALLIED");
            Require(activation == await apis[1].ActivateWorldObjectAsync(replacement.Id, accounts[1].Character, Beacon, "activate-rally-beacon", stop),
                "The authorized edit could not recover its original receipt on the new host.");

            await GatherAtCamp();
            await Strike(0, OrdinaryGuard);
            for (var i = 0; i < accounts.Length; i++)
            {
                var status = await apis[i].ExplorationAsync(replacement.Id, accounts[i].Character, stop);
                Require(i == 0 ? status.Drops.Length == 0 : status.Drops is [{ Id: var id }] && id == drops[i].Id,
                    $"Seat {i + 1} has unexpected loot after reopening the world.");
                var pickup = await apis[i].PickUpAsync(replacement.Id, accounts[i].Character, drops[i].Id, stop);
                var retry = await apis[i].PickUpAsync(replacement.Id, accounts[i].Character, drops[i].Id, stop);
                var bag = await apis[i].InventoryAsync(accounts[i].Character, stop);
                BackendItem[] expected = i == 0 ? [new(Prize, 1), new(Supply, 1)] : [new(Prize, 1)];
                Require(pickup == retry && (i != 0 || pickup == firstPickup) && bag.Items.SequenceEqual(expected) &&
                    status.Nodes.All(node => node.Key != Supply),
                    $"Seat {i + 1} did not receive exactly one durable reward.");
                if (i == 0)
                {
                    var replay = await apis[i].ClaimCollectionAsync(replacement.Id, accounts[i].Character, Supply, 1, stop);
                    Require(replay == supply, "The owner could not retrieve the chest receipt after takeover.");
                }
            }

            if (fixture.ResumeAuthority)
            {
                for (var hit = 0; hit < 16 && Actor(seats[0], OrdinaryGuard) is { Health: > 0 }; hit++)
                    await Strike(0, OrdinaryGuard);
                Require(Actor(seats[0], OrdinaryGuard) is { Health: 0 }, "The resumed ordinary fight did not finish.");
                var result = await apis[0].ExplorationAsync(room, accounts[0].Character, stop);
                Require(result.Drops is [{ Item.Key: Prize } timed] && timed.Id != drops[0].Id,
                    "The resumed ordinary fight did not produce exactly one distinct drop.");
            }

            await apis[^1].LeavePersonalWorldAsync(world, accounts[^1].Character, stop);
            await ExpectDenied(() => apis[^1].RecoverPersonalWorldAsync(world, room, accounts[^1].Character, stop));
            var separate = await apis[^1].OpenPersonalWorldAsync("expedition", accounts[^1].Character, stop);
            Require(separate.Room.WorldId != world && separate.Room.Id != replacement.Id, "The guest's own world reused the visited branch.");
            mechanisms[^1].Dispose();
            seats[^1].Dispose();
            seats[^1] = Dial(apis[^1], separate, out mechanisms[^1]);
            await Until(() => seats[^1] is { State: ClientState.Active, RecordsReady: true } &&
                Actor(seats[^1], CriticalGuard) is { Health: > 0 } && mechanisms[^1].ReadVisibleWorldObjects() is [{ Key: Beacon, Active: false }],
                "the former guest's independent world with its own beacon and encounter");
            Console.WriteLine($"PERSONAL_WORLD_PASS {world} {room} {replacement.Id} {oldEpoch} {seats[0].Epoch}");
        }
        finally
        {
            foreach (var view in mechanisms)
                view?.Dispose();
            foreach (var seat in seats)
                seat?.Dispose();
            foreach (var api in apis)
                api.Dispose();
        }

        async Task<RoomReconnectTarget?> ResolveSeatAsync(BackendClient api, BackendGrant grant, CancellationToken token)
        {
            var location = await api.LocateRoomSeatAsync(grant.Room.Id, grant.CharacterId, token);
            return location is null ? null : new(location.Node.Udp, location.Node.DirectIp, location.Node.UdpIdentity, location.AuthorityGeneration);
        }

        async Task<BackendRoomSeatLocation> WaitForReplacementEndpointAsync(string room)
        {
            using var waiting = CancellationTokenSource.CreateLinkedTokenSource(stop);
            waiting.CancelAfter(TimeSpan.FromSeconds(35));
            while (true)
            {
                var location = await apis[0].LocateRoomSeatAsync(room, accounts[0].Character, waiting.Token);
                if (location?.Node.Id == fixture.Survivor)
                    return location;
                await Task.Delay(100, waiting.Token);
            }
        }

        async Task Strike(int index, uint target)
        {
            var seat = seats[index];
            await Until(() => Actor(seat, seat.ActorId) is { AttackImpactTick: 0 } fighter && fighter.AttackReadyTick <= seat.LatestTick,
                $"seat {index + 1} waiting for attack readiness");
            var before = Actor(seat, target)!.Value.Health;
            var payload = new byte[8];
            BinaryPrimitives.WriteUInt32LittleEndian(payload, Actor(seat, seat.ActorId)!.Value.MotionRevision);
            BinaryPrimitives.WriteUInt32LittleEndian(payload.AsSpan(4), target);
            Require(seat.TryQueueAction(1, payload, out var sequence), $"Seat {index + 1} could not submit melee.");
            var applied = false;
            await Until(() =>
            {
                foreach (var result in seat.Results)
                    if (result.Sequence == sequence)
                    {
                        Require(result.Code == ResultCode.Applied, $"Seat {index + 1} melee rejected: {result.Code}; " +
                            $"position {Actor(seat, seat.ActorId)?.Position}, target {Actor(seat, target)?.Position}, tick {result.Tick}.");
                        applied = true;
                    }
                return applied && seats.All(client => Actor(client, target) is { } actor && actor.Health < before);
            }, $"seat {index + 1} confirming melee on {target}");
        }

        Task GatherAtCamp() => Until(() =>
        {
            for (var i = 0; i < seats.Length; i++)
            {
                var position = Actor(seats[i], seats[i].ActorId)!.Value.Position;
                directions[i] = new(Math.Abs(position.X) <= 120 ? 0 : -Math.Sign(position.X),
                    Math.Abs(position.Z) <= 120 ? 0 : -Math.Sign(position.Z));
            }
            return directions.All(direction => direction == default);
        }, "gathering the players at the camp");

        async Task Until(Func<bool> ready, string phase, bool allowDisconnected = false, int seconds = 8)
        {
            using var phaseTimeout = CancellationTokenSource.CreateLinkedTokenSource(stop);
            phaseTimeout.CancelAfter(TimeSpan.FromSeconds(seconds));
            try
            {
                while (!ready())
                {
                    for (var i = 0; i < seats.Length; i++)
                    {
                        seats[i].Update(directions[i]);
                        Require(allowDisconnected || seats[i].State is not (ClientState.Disconnected or ClientState.Failed),
                            $"Seat {i + 1} lost GNS while {phase} at tick {seats[i].LatestTick}: " +
                            $"{seats[i].ServerFailure} {seats[i].Error} ({seats[i].TransportReason}).");
                    }
                    await Task.Delay(8, phaseTimeout.Token);
                }
            }
            catch (OperationCanceledException) when (phaseTimeout.IsCancellationRequested)
            {
                throw new TimeoutException($"Personal-world fixture timed out {phase}: " + string.Join(" / ",
                    seats.Select(seat => $"{seat.State} at {seat.LatestTick}, critical {Actor(seat, CriticalGuard)?.Health}, " +
                        $"ordinary {Actor(seat, OrdinaryGuard)?.Health}, {seat.ServerFailure} {seat.Error}")));
            }
        }
    }

    private static GameClient Dial(BackendClient api, BackendGrant grant, out StateGraphBinding<WorldObjectsGraphMechanism> mechanisms,
        Func<CancellationToken, Task<RoomReconnectTarget?>>? resolve = null)
    {
        var node = grant.Room.Node;
        var client = new GameClient(new ClientOptions
        {
            MapCollision = api.CreateMapCollision(grant.Map), ExpectedUdpHost = node.UdpIdentity,
            Reconnect = resolve is null ? null : new ReconnectPolicy { MaxDuration = TimeSpan.FromSeconds(38), MaxAttempts = 8 },
        }, resolveReconnect: resolve);
        mechanisms = WorldObjectsGraph.Bind(client);
        client.Connect(node.Udp, grant.Room.Id, grant.GetTicketBytes(), authorityGeneration: grant.AuthorityGeneration ?? "");
        return client;
    }

    private static ActorState? Actor(GameClient client, uint actorId)
    {
        foreach (var actor in client.LatestActors)
            if (actor.Id == actorId)
                return actor;
        return null;
    }

    private static async Task ExpectDenied(Func<Task> action)
    {
        try { await action(); }
        catch (BackendException error) when (error.Status is HttpStatusCode.Forbidden or HttpStatusCode.NotFound) { return; }
        throw new InvalidOperationException("Expected the personal-world operation to be denied.");
    }

    private static void Require(bool valid, string failure)
    {
        if (!valid)
            throw new InvalidOperationException(failure);
    }
}
