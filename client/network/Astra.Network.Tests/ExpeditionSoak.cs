using System.Buffers.Binary;
using System.Diagnostics;
using Astra.Network;

internal static class ExpeditionSoak
{
    private const uint FirstGuard = 1U << 31;

    internal static async Task RunAsync(string entry, string peer, int seconds, bool profile = false)
    {
        using var deadline = new CancellationTokenSource(profile ? TimeSpan.FromMinutes(60) : TimeSpan.FromSeconds(seconds + 95));
        var stop = deadline.Token;
        var seats = Enumerable.Range(0, 8).Select(i => new Seat(entry, i)).ToArray();
        var watch = new Stopwatch();
        try
        {
            BackendGrant[] grants;
            if (profile)
            {
                // The driver paces real HTTP registration across all its SDK processes,
                // then releases already authenticated groups into distinct rooms together.
                for (var i = 0; i < seats.Length; i++)
                {
                    Require(await Console.In.ReadLineAsync(stop) == "register", "Expected registration signal.");
                    await seats[i].Register(stop);
                    Console.WriteLine($"Profile registered {i + 1}.");
                }
                Require(await Console.In.ReadLineAsync(stop) == "join", "Expected measurement start signal.");
                deadline.CancelAfter(TimeSpan.FromSeconds(seconds + 95));
                var forest = await seats[0].Api.CreateRoomAsync("Profile forest", "expedition", false, stop);
                grants = await Task.WhenAll(seats.Select(s => s.Api.ReserveAsync(forest.Id, s.Character, stop)));
            }
            else
            {
                await Task.WhenAll(seats.Select(s => s.Register(stop)));
                grants = await MatchmakingAcceptance.MatchEightAsync(entry, "expedition",
                    seats.Select(s => s.Api).ToArray(), seats.Select(s => s.Character).ToArray(), stop);
            }
            var room = grants[0].Room;
            Require(room.Capacity == 8 && grants.All(g => g.Room.Id == room.Id), "Expected eight seats in one expedition.");
            GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
            for (var i = 0; i < seats.Length; i++)
                seats[i].Connect(grants[i]);
            await Until(() => seats.All(s => s.Client.State == ClientState.Active), "eight UDP baselines");
            Require(seats.Select(s => s.Client.ActorId).Distinct().Count() == 8 &&
                seats.All(s => s.Client.Epoch == seats[0].Client.Epoch), "The eight seats did not share one world.");
            watch.Start();
            await Until(() => seats[0].Client.RecordsReady, "initial forest portal records");
            var door = seats[0].Client.ReadVisiblePortals().Single();
            Console.WriteLine($"Eight explorers active in room {room.Id} on {room.Node.Id}; requested {seconds}s.");

            // Keep the first guard alive until everyone has landed a verified hit.
            await Until(() => seats.All(s => s.FirstHit), "eight distinct guard contributors", 30);
            foreach (var s in seats) s.AllowRepeat = true;
            await Until(() => Find(seats[0].Client, FirstGuard) is { Health: 0 }, "guard defeat");
            async Task<BackendLoot> ReadPersonalDrop(Seat seat)
            {
                var timer = Stopwatch.StartNew();
                while (timer.Elapsed < TimeSpan.FromSeconds(15))
                {
                    var status = await seat.Api.ExplorationAsync(room.Id, seat.Character, stop);
                    if (status.Drops.Length > 0)
                        return status.Drops.Single();
                    await Task.Delay(100, stop);
                }
                throw new TimeoutException("Personal guard drop did not become available after defeat.");
            }
            var drops = await WhilePlaying(Task.WhenAll(seats.Select(ReadPersonalDrop)));
            var ids = new HashSet<string>();
            for (var i = 0; i < seats.Length; i++)
            {
                var loot = drops[i];
                Require(ids.Add(loot.Id), "Two contributors shared a personal drop.");
                seats[i].Waypoint = loot.Position;
            }
            var receipts = await WhilePlaying(Task.WhenAll(seats.Select((s, i) => s.Api.PickUpAsync(room.Id, s.Character, drops[i].Id, stop))));
            var repeated = await WhilePlaying(Task.WhenAll(seats.Select((s, i) => s.Api.PickUpAsync(room.Id, s.Character, drops[i].Id, stop))));
            Require(receipts.SequenceEqual(repeated) && receipts.All(r => r.Item == new BackendItem("forest-mark", 1) &&
                r.Progress == new BackendProgress(1, 0)), "The eight pickup receipts did not settle exactly once.");
            foreach (var s in seats)
            {
                s.Waypoint = null;
                s.FirstKillComplete = true;
            }

            await AtTime(Math.Max(13, seconds * 0.35));
            var checkpoint = await WhilePlaying(Task.WhenAll(seats.Select(s => s.Api.CharactersAsync(stop))));
            Require(checkpoint.All(chars => PositionFrom(chars.Single()) is { } pos && pos != default),
                "An active seat had no persisted expedition movement after the checkpoint interval.");

            var absent = seats[0];
            var actor = absent.Client.ActorId;
            var epoch = absent.Client.Epoch;
            var othersBefore = seats.Skip(1).Select(s => (s.Client.LatestTick, s.Client.LastMoveAcknowledged, s.MovementChanges)).ToArray();
            absent.Paused = true;
            absent.Client.Disconnect();
            await AtTime(watch.Elapsed.TotalSeconds + 1.3);
            for (var i = 1; i < seats.Length; i++)
                Require(seats[i].Client.LatestTick > othersBefore[i - 1].LatestTick &&
                    seats[i].Client.LastMoveAcknowledged > othersBefore[i - 1].LastMoveAcknowledged &&
                    seats[i].MovementChanges > othersBefore[i - 1].MovementChanges,
                    $"Seat {i} stopped moving, receiving snapshots or acknowledging input while its teammate was offline.");
            absent.Client.Reconnect();
            absent.Paused = false;
            await Until(() => absent.Client.State == ClientState.Active, "same-seat reconnect");
            Require(absent.Client.ActorId == actor && absent.Client.Epoch == epoch, "Reconnect replaced the original actor or room.");

            await AtTime(Math.Max(watch.Elapsed.TotalSeconds, seconds * 0.65));
            var traveller = seats[^1];
            var observer = seats[0];
            var oldActor = traveller.Client.ActorId;
            observer.Waypoint = new(door.Position.X - 600, door.Position.Z);
            traveller.Waypoint = door.Position;
            await Until(() => Find(observer.Client, oldActor) is { } seen &&
                DistanceSquared(seen.Position, door.Position) <= (long)door.Radius * door.Radius, "observe the traveller at the portal");
            var parentTicks = seats[..^1].Select(s => s.Client.LatestTick).ToArray();
            await Travel(traveller, room.Id, door, "forest-chamber");
            await Until(() => Find(observer.Client, oldActor) is null, "observe the traveller leaving the forest");
            var child = traveller.Grant;
            await Travel(traveller, child.Room.Id, traveller.Client.ReadVisiblePortals().Single(), "expedition");
            await Until(() => Find(observer.Client, traveller.Client.ActorId) is not null, "observe the traveller back in the forest");
            observer.Waypoint = null;
            Require(traveller.Grant.Room.Id == room.Id &&
                seats[..^1].Select((s, index) => s.Client.LatestTick > parentTicks[index]).All(x => x),
                "The portal did not return the traveller to the original seven advancing peers.");

            await AtTime(seconds);
            foreach (var s in seats) s.Hold = true;
            await AtTime(watch.Elapsed.TotalSeconds + 0.6);
            var finalPositions = seats.Select(s => Find(s.Client, s.Client.ActorId)!.Value.Position).ToArray();
            var elapsed = watch.Elapsed.TotalSeconds;
            await Task.WhenAll(seats.Select(s => s.Api.LeaveAsync(room.Id, s.Character, stop)));
            var readHost = room.Node.Api == entry ? peer : entry;
            await Task.WhenAll(seats.Select((s, i) => s.VerifySave(profile ? null : readHost, finalPositions[i], stop)));
            var rtt = seats.SelectMany(s => s.RttSamples).Order().ToArray();
            // The fixture uses 20 Hz snapshots and 30 Hz movement. Leave room for the deliberate reconnect/portals.
            Require(seats.All(s => s.Snapshots >= seconds * 15 && s.Acknowledgements >= (ulong)seconds * 20 &&
                s.MovementChanges >= seconds && s.RttSamples.Count > 0), "A seat made insufficient input or snapshot progress.");
            Console.WriteLine($"8-player expedition PASS: {elapsed:F2}s, snapshots {seats.Sum(s => s.Snapshots)} " +
                $"(per seat {seats.Min(s => s.Snapshots)}..{seats.Max(s => s.Snapshots)}), " +
                $"acknowledged movement sequences {seats.Sum(s => (long)s.Acknowledgements)}, " +
                $"observed position changes {seats.Sum(s => s.MovementChanges)}, hit events {seats.Sum(s => s.Hits)}.");
            Console.WriteLine($"SDK smoothed RTT sampled at pong, n={rtt.Length}, p50={Percentile(rtt, 0.50):F2} ms, " +
                $"p95={Percentile(rtt, 0.95):F2} ms, max={rtt[^1]:F2} ms. First kill, 8 personal pickups + retries, " +
                $"same-seat resume with seven active peers, portal round trip, 8 online checkpoints and 8 final " +
                $"{(profile ? "single-host" : "cross-host")} saves verified.");

            async Task Travel(Seat s, string from, BackendPortal portal, string destination)
            {
                s.Waypoint = portal.Position;
                await Until(() => Find(s.Client, s.Client.ActorId) is { } self &&
                    DistanceSquared(self.Position, portal.Position) < (long)portal.Radius * portal.Radius / 9, "reach " + portal.Key);
                s.Paused = true; // The HTTP transfer releases its source seat before the response returns.
                var grant = await WhilePlaying(s.Api.TraverseAsync(from, s.Character, portal.Key, Guid.NewGuid().ToString("N"), stop));
                Require(grant.Room.Mode == destination, "Incorrect portal destination.");
                s.Connect(grant);
                s.Waypoint = grant.Map!.Camp;
                s.Paused = false;
                await Until(() => s.Client.State == ClientState.Active && s.Client.RecordsReady, "portal UDP baseline");
                s.Waypoint = null;
            }
        }
        finally { foreach (var s in seats) s.Dispose(); }

        async Task Until(Func<bool> finished, string phase, double limit = 18)
        {
            var timer = Stopwatch.StartNew();
            while (!finished())
            {
                if (timer.Elapsed.TotalSeconds > limit)
                    throw new TimeoutException($"{phase} timed out at {watch.Elapsed.TotalSeconds:F1}s: " +
                        string.Join(" / ", seats.Select(s => s.Describe())));
                await Pump();
            }
        }

        async Task<T> WhilePlaying<T>(Task<T> work)
        {
            while (!work.IsCompleted)
                await Pump();
            return await work;
        }

        async Task AtTime(double target)
        {
            while (watch.Elapsed.TotalSeconds < target)
                await Pump();
        }

        async Task Pump()
        {
            foreach (var s in seats)
                s.Update(watch.Elapsed.TotalSeconds);
            await Task.Delay(8, stop);
        }
    }

    private static double Percentile(double[] sorted, double fraction) => sorted[(int)Math.Ceiling(sorted.Length * fraction) - 1];

    private sealed class Seat(string entry, int index) : IDisposable
    {
        internal BackendClient Api { get; } = new(entry);
        internal GameClient Client { get; private set; } = null!;
        internal BackendGrant Grant { get; private set; } = null!;
        internal string Character { get; private set; } = "";
        internal bool Paused, Hold, FirstHit, AllowRepeat, FirstKillComplete;
        internal Position? Waypoint;
        internal int Snapshots, MovementChanges, Hits;
        internal ulong Acknowledgements;
        internal readonly List<double> RttSamples = [];
        private readonly string _username = Guid.NewGuid().ToString("N"), _password = Guid.NewGuid().ToString("N");
        private ulong _ack, _pongs;
        private Position? _lastPosition;
        private double _nextTry;

        internal async Task Register(CancellationToken stop)
        {
            var name = $"Explorer {index + 1}";
            await Api.RegisterAsync(_username, name, _password, stop: stop);
            await Api.LoginAsync(_username, _password, stop);
            Character = ((await Api.CharactersAsync(stop)).Single()).Id;
        }

        internal void Connect(BackendGrant grant)
        {
            Client?.Dispose();
            Grant = grant;
            Client = new GameClient(new ClientOptions { AllowDirectIp = grant.Room.Node.DirectIp,
                MapCollision = Api.CreateMapCollision(grant.Map) });
            Client.AuthorityUpdated += update =>
            {
                if (update.Stream != AuthorityStream.Snapshot) return;
                if (update.Baseline)
                {
                    _ack = Client.LastMoveAcknowledged;
                    _lastPosition = null;
                    _pongs = 0;
                    return;
                }
                Snapshots++;
                if (Client.LastMoveAcknowledged >= _ack) Acknowledgements += Client.LastMoveAcknowledged - _ack;
                _ack = Client.LastMoveAcknowledged;
                if (Find(Client, Client.ActorId) is { } self)
                {
                    if (_lastPosition.HasValue && _lastPosition != self.Position) MovementChanges++;
                    _lastPosition = self.Position;
                }
            };
            Client.Connect(grant.Room.Node.Udp, grant.Room.Id, grant.GetTicketBytes());
        }

        internal void Update(double elapsed)
        {
            if (Paused) return;
            MoveDirection direction = default;
            if (!Hold && Find(Client, Client.ActorId) is { Health: > 0 } self)
            {
                var goal = Waypoint;
                if (goal is null && Grant.Room.Mode == "expedition")
                {
                    ActorState? target = null;
                    foreach (var actor in Client.LatestActors)
                        if (actor.Id >= FirstGuard && actor.Health > 0 && (FirstKillComplete || actor.Id == FirstGuard) &&
                            (target is null || actor.Id < target.Value.Id)) target = actor;
                    var angle = elapsed * 1.3 + index * Math.Tau / 8;
                    if (target is { } guard)
                    {
                        goal = new(guard.Position.X + (int)(380 * Math.Cos(angle)), guard.Position.Z + (int)(380 * Math.Sin(angle)));
                        if ((!FirstHit || AllowRepeat) && elapsed >= _nextTry && DistanceSquared(self.Position, guard.Position) <= 700L * 700 &&
                            Client.PendingActions == 0 && self.AttackImpactTick == 0 && self.AttackReadyTick <= Client.LatestTick)
                        {
                            Span<byte> payload = stackalloc byte[8];
                            BinaryPrimitives.WriteUInt32LittleEndian(payload, self.MotionRevision);
                            BinaryPrimitives.WriteUInt32LittleEndian(payload[4..], guard.Id);
                            if (Client.TryQueueAction(1, payload, out _)) _nextTry = elapsed + 0.5;
                        }
                    }
                    else if (FirstKillComplete)
                        goal = new(2400 + (int)(1600 * Math.Cos(angle)), -800 + (int)(600 * Math.Sin(angle)));
                }
                if (goal is { } point)
                    direction = new(Direction(point.X - self.Position.X), Direction(point.Z - self.Position.Z));
            }
            Client.Update(direction);
            if (Client.State is ClientState.Failed or ClientState.Disconnected)
                throw new InvalidOperationException($"Unexpected seat {index} disconnect: {Client.Error}, {Client.TransportReason}.");
            if (Client.Probes.Acknowledged > _pongs)
                RttSamples.Add(Client.RoundTripMilliseconds);
            _pongs = Client.Probes.Acknowledged;
            foreach (var e in Client.Events)
                if (e.Kind == 2 && e.Source == Client.ActorId && e.Target >= FirstGuard && e.Value > 0)
                {
                    Hits++;
                    if (e.Target == FirstGuard) FirstHit = true;
                }
        }

        internal async Task VerifySave(string? loginOrigin, Position expected, CancellationToken stop)
        {
            using var restored = loginOrigin == null ? null : new BackendClient(loginOrigin);
            if (restored != null) await restored.LoginAsync(_username, _password, stop);
            var reader = restored ?? Api;
            var character = (await reader.CharactersAsync(stop)).Single();
            var inventory = await reader.InventoryAsync(Character, stop);
            Require(character.Id == Character && PositionFrom(character) == expected &&
                (!character.Save!.Data.TryGetProperty("experience", out var experience) || experience.GetInt64() == 0) &&
                inventory.Items is [{ Key: "forest-mark", Quantity: 1 }], $"Character {index} lost the final position, XP or reward.");
        }

        internal string Describe() => $"seat{index}:{Client.State} tick{Client.LatestTick} self={Find(Client, Client.ActorId)?.Position} " +
            $"guard={Find(Client, FirstGuard)?.Health} hits={Hits}";
        public void Dispose() { Client?.Dispose(); Api.Dispose(); }
    }

    private static int Direction(int delta) => Math.Abs(delta) <= 65 ? 0 : Math.Sign(delta);
    private static long DistanceSquared(Position a, Position b)
    {
        long dx = (long)a.X - b.X, dz = (long)a.Z - b.Z;
        return dx * dx + dz * dz;
    }
    private static ActorState? Find(GameClient client, uint id)
    {
        foreach (var state in client.LatestActors) if (state.Id == id) return state;
        return null;
    }
    private static Position? PositionFrom(BackendCharacter c)
    {
        if (c.Save!.Data.TryGetProperty("positions", out var positions) && positions.TryGetProperty("expedition", out var point))
            return new(point.GetProperty("x").GetInt32(), point.GetProperty("z").GetInt32());
        return null;
    }
    private static void Require(bool valid, string message)
    {
        if (!valid) throw new InvalidOperationException(message);
    }
}
