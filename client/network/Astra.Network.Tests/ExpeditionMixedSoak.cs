using System.Buffers.Binary;
using System.Diagnostics;
using System.Globalization;
using System.Net.Security;
using System.Security.Cryptography;
using System.Security.Cryptography.X509Certificates;
using System.Text.Json;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static partial class ExplorationChecks
{
    private const string HotspotCollection = "soak_hotspot";
    private static readonly RoomRecordKey FirstHotspotRecord = new(HotspotCollection, "0");

    internal static async Task RunMixedSoakAsync(string[] args)
    {
        const string usage = "Usage: expedition-mixed-soak <entry> <readback> <seconds> <offline-ms> <label> [manifest-sha256] [--tls-pin <sha256>]";
        if (args.Length < 6 || !int.TryParse(args[3], NumberStyles.None, CultureInfo.InvariantCulture, out var seconds) ||
            seconds is < 1 or > 86400 || !int.TryParse(args[4], NumberStyles.None, CultureInfo.InvariantCulture, out var offlineMs) ||
            offlineMs is < 300 or > 5000 || string.IsNullOrWhiteSpace(args[5]) || args[5].Length > 24)
            throw new ArgumentException(usage);

        var label = args[5];
        var release = args.Length > 6 && args[6] != "--tls-pin" ? args[6] : null;
        var pinOption = release is null ? 6 : 7;
        var tlsPin = (args.Length - pinOption) switch
        {
            0 => null,
            2 when args[pinOption] == "--tls-pin" && args[pinOption + 1].Length == 64 => Convert.FromHexString(args[pinOption + 1]),
            _ => throw new ArgumentException(usage),
        };
        using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(seconds + 100));
        var seats = Enumerable.Range(0, 2).Select(i => new SoakSeat(args[1], args[2], release, tlsPin, i)).ToArray();
        try
        {
            if (OperatingSystem.IsMacOS())
                NativeTransport.LoadMacArm64ForAcceptance(Path.Combine(AppContext.BaseDirectory, "libastra_native.dylib"));
            else
                GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
            foreach (var seat in seats)
                await seat.Prepare(deadline.Token);

            var elapsed = Stopwatch.StartNew();
            EmitSoak(new { Event = "start", Label = label, MinimumSeconds = seconds, Entry = args[1], Readback = args[2] });
            var rounds = 0;
            do
                await RunMixedRound(seats, label, ++rounds, offlineMs, elapsed, deadline.Token);
            while (elapsed.Elapsed < TimeSpan.FromSeconds(seconds));
            EmitSoak(new { Event = "complete", Label = label, ElapsedMs = elapsed.Elapsed.TotalMilliseconds, Rounds = rounds });
        }
        finally
        {
            foreach (var seat in seats)
                seat.Dispose();
        }
    }

    private static async Task RunMixedRound(SoakSeat[] seats, string label, int round, int offlineMs, Stopwatch elapsed, CancellationToken runStop)
    {
        using var roundLimit = CancellationTokenSource.CreateLinkedTokenSource(runStop);
        roundLimit.CancelAfter(TimeSpan.FromSeconds(90));
        var stop = roundLimit.Token;
        var forest = await seats[0].Api.CreateRoomAsync("Mixed expedition soak", "expedition", false, stop);
        var grants = await Task.WhenAll(seats.Select(seat => seat.Api.ReserveAsync(forest.Id, seat.Character, stop)));
        Require(forest.Capacity >= seats.Length && grants.All(grant => grant.Room.Id == forest.Id),
            "Both expedition reservations must be in the same room.");
        await seats[0].Api.PrepareUdpAsync(grants[0].Room.Node, stop);
        using var playerA = Connect(seats[0].Api, grants[0]);
        using var playerB = Connect(seats[1].Api, grants[1]);
        GameClient[] clients = [playerA, playerB];
        var directions = new MoveDirection[2];
        var actors = new uint[2];
        var revisions = new uint[2];
        var eastTicks = new ulong[2];
        var snapshots = new int[2];
        var hits = new int[2];
        var hotspotUpdates = new int[2];
        var hotspotDuringCombat = new int[2];
        var hotspotRecordCounts = new int[2];
        var hotspotRevisions = new ulong[2];
        var defeats = new List<Position>[] { [], [] };
        var sent = new Dictionary<ulong, long>[] { [], [] };
        var confirmed = new HashSet<ulong>[] { [], [] };
        var applied = new int[2];
        int offline = -1;
        ulong epoch = 0;
        uint guardRevision = 0;
        bool pursuing = false;
        bool finishing = false;

        for (var i = 0; i < clients.Length; i++)
        {
            var index = i;
            clients[i].AuthorityUpdated += update => Observe(index, update);
        }
        await Until(() => clients.All(client => client.State == ClientState.Active && client.RecordsReady && Actor(client, Guard) is { Health: > 0 }) &&
            hotspotUpdates.All(count => count >= 2), "initial actors, baselines and live hotspot");
        epoch = playerA.Epoch;
        Require(epoch != 0 && playerB.Epoch == epoch && playerA.ActorId != playerB.ActorId &&
            hotspotRecordCounts[0] == hotspotRecordCounts[1] && hotspotRecordCounts[0] > 1,
            "The two seats lacked the same authority epoch or dense shared hotspot.");
        guardRevision = Actor(playerA, Guard)!.Value.MotionRevision;
        for (var i = 0; i < clients.Length; i++)
        {
            actors[i] = clients[i].ActorId;
            revisions[i] = Self(i).MotionRevision;
            Require(Self(i).Position.X < SeamX && SeesMarker(i, "west-marker"), "The round started outside west AOI.");
        }
        pursuing = true;

        await Strike(0, "west melee");
        await Cross(0);
        Require(eastTicks[1] == 0 && Self(1).Position.X < SeamX && SeesMarker(1, "west-marker"),
            "The second player crossed or acquired the first player's AOI early.");
        await Strike(0, "east melee");

        // Keep the west player fighting and receiving shared hotspot changes while the east player is offline.
        await Ready(1, "west melee during peer outage");
        var beforeOffline = (Snapshots: snapshots[1], Hotspot: hotspotUpdates[1], Tick: playerB.LatestTick);
        var outageStarted = Stopwatch.GetTimestamp();
        offline = 0;
        playerA.Disconnect();
        var offlineStrike = Send(1);
        await Until(() => Stopwatch.GetElapsedTime(outageStarted).TotalMilliseconds >= offlineMs &&
            snapshots[1] > beforeOffline.Snapshots && hotspotUpdates[1] > beforeOffline.Hotspot && confirmed[1].Contains(offlineStrike.Sequence),
            "live west combat and hotspot while the east seat is offline");
        var offlineSnapshots = snapshots[1] - beforeOffline.Snapshots;
        var offlineHotspot = hotspotUpdates[1] - beforeOffline.Hotspot;
        var offlineTicks = playerB.LatestTick - beforeOffline.Tick;
        var reconnectStarted = Stopwatch.GetTimestamp();
        playerA.Reconnect();
        offline = -1;
        await Until(() => playerA.State == ClientState.Active && playerA.RecordsReady && Actor(playerA, Guard) is { Health: > 0 } &&
            SeesMarker(0, "east-marker"), "east player restoring its original actor and complete record baseline");
        Require(playerA.ActorId == actors[0] && playerA.Epoch == epoch && Self(0).MotionRevision == revisions[0],
            "Reconnection replaced the original actor or world.");
        EmitSoak(new { Event = "reconnect", Room = forest.Id, Actor = actors[0], Epoch = epoch, ElapsedMs = elapsed.Elapsed.TotalMilliseconds,
            OutageMs = Stopwatch.GetElapsedTime(outageStarted).TotalMilliseconds,
            RecoveryMs = Stopwatch.GetElapsedTime(reconnectStarted).TotalMilliseconds,
            PeerSnapshots = offlineSnapshots, PeerTicks = offlineTicks, PeerHotspotUpdates = offlineHotspot,
            PeerAction = offlineStrike.Sequence });
        await Confirm(1, offlineStrike, "west melee during peer outage");
        await Cross(1);
        await Strike(1, "east melee");
        Require(eastTicks[0] > 0 && eastTicks[1] > eastTicks[0] && hotspotDuringCombat.All(count => count > 0) &&
            clients.All(client => Actor(client, Guard) is { Health: > 0 }),
            "Missing ordered crossing, concurrent hotspot traffic or the original living guard.");

        finishing = true;
        for (var i = 0; i < 16 && Actor(playerA, Guard) is { Health: > 0 }; i++)
            await Strike(i % 2, "finish guard");
        await Until(() => clients.All(client => Actor(client, Guard) is { Health: 0 }) &&
            defeats.All(events => events.Count == 1), "both seats observing one shared guard defeat");
        Require(defeats[0][0] == defeats[1][0] && defeats[0][0].X >= SeamX && sent.All(actions => actions.Count == 0),
            "The authoritative defeat was inconsistent across the seam, or an action receipt remained unconfirmed.");
        pursuing = false;

        var drops = await WhilePlaying(Task.WhenAll(seats.Select(WaitForDrop)));
        Require(drops[0].Id != drops[1].Id && drops.All(drop => drop.Item == new BackendItem("seam-mark", 1) &&
            drop.Experience == 0 && drop.Position == defeats[0][0]), "Missing unique, correctly located personal drops without experience.");
        for (var index = 0; index < clients.Length; index++)
        {
            var i = index;
            await Until(() =>
            {
                if (At(clients[i], drops[i].Position, 1000))
                {
                    directions[i] = default;
                    return true;
                }
                var delta = drops[i].Position;
                directions[i] = new(Math.Sign(delta.X - Self(i).Position.X), Math.Sign(delta.Z - Self(i).Position.Z));
                return false;
            }, "inside pickup range");
        }
        await WhilePlaying(RejectForeignDrop());
        var taken = await WhilePlaying(Task.WhenAll(seats.Select((seat, i) => seat.Api.PickUpAsync(forest.Id, seat.Character, drops[i].Id, stop))));
        var repeated = await WhilePlaying(Task.WhenAll(seats.Select((seat, i) => seat.Api.PickUpAsync(forest.Id, seat.Character, drops[i].Id, stop))));
        Require(taken.SequenceEqual(repeated) && taken.All(receipt => receipt.Progress.Experience == 0),
            "Repeated pickups changed the receipt or granted character experience.");

        // Leave the durable characters west so the next round can start fresh without new accounts.
        for (var i = 0; i < clients.Length; i++)
            directions[i] = new(-1, 0);
        await Until(() =>
        {
            for (var i = 0; i < clients.Length; i++)
                if (Self(i).Position.X <= SeamX - 600)
                    directions[i] = default;
            return directions.All(direction => direction == default);
        }, "return to the west staging point");
        await Until(() => clients.Select((client, i) => client.Epoch == epoch && client.ActorId == actors[i] && SeesMarker(i, "west-marker")).All(value => value),
            "original room and west records after returning");
        await Task.WhenAll(seats.Select(seat => seat.Api.LeaveAsync(forest.Id, seat.Character, stop)));
        await seats[0].Api.CloseRoomAsync(forest.Id, stop);
        await Task.WhenAll(seats.Select(seat => seat.VerifySave(round, stop)));
        EmitSoak(new { Event = "round", Label = label, Round = round, Node = forest.Node.Id, Udp = forest.Node.Udp,
            ElapsedMs = elapsed.Elapsed.TotalMilliseconds,
            SignedUdp = !forest.Node.DirectIp, Room = forest.Id, CharacterIds = seats.Select(seat => seat.Character).ToArray(),
            DropIds = drops.Select(drop => drop.Id).ToArray(), Crossings = eastTicks, Snapshots = snapshots, HotspotUpdates = hotspotUpdates,
            HotspotRecords = hotspotRecordCounts[0], HotspotDuringCombat = hotspotDuringCombat, ActionCount = applied.Sum(), ExperienceEach = 0 });

        ActorState Self(int index) => Actor(clients[index], clients[index].ActorId)!.Value;
        bool SeesMarker(int index, string key) => clients[index].ReadVisiblePortals() is [{ Key: var actual }] && actual == key;

        void Observe(int index, AuthorityUpdate update)
        {
            var client = clients[index];
            if (update.Stream == AuthorityStream.Records)
            {
                if (!client.Records.TryGetValue(FirstHotspotRecord, out var first))
                    return;
                Require(first.Length == sizeof(ulong), "The hotspot revision has the wrong record width.");
                var revision = BinaryPrimitives.ReadUInt64LittleEndian(first.Span);
                var count = 0;
                foreach (var (key, value) in client.Records)
                {
                    if (key.Collection != HotspotCollection)
                        continue;
                    Require(value.Length == sizeof(ulong) && BinaryPrimitives.ReadUInt64LittleEndian(value.Span) == revision,
                        "One committed hotspot view mixed different source ticks.");
                    count++;
                }
                Require(revision <= update.Tick && revision >= hotspotRevisions[index] &&
                    (hotspotRecordCounts[index] == 0 || count == hotspotRecordCounts[index]), "The hotspot replayed or lost records.");
                hotspotRecordCounts[index] = count;
                if (revision > hotspotRevisions[index])
                {
                    hotspotRevisions[index] = revision;
                    hotspotUpdates[index]++;
                    if (sent[index].Count > 0 || Actor(client, client.ActorId) is { AttackImpactTick: > 0 })
                        hotspotDuringCombat[index]++;
                }
                return;
            }
            snapshots[index]++;
            if (!pursuing)
                return;
            Require(client.Epoch == epoch && client.ActorId == actors[index] &&
                Actor(client, actors[index]) is { Health: > 0, Space: 0 } self && self.MotionRevision == revisions[index],
                "A player's authority or motion generation changed during the same-room pursuit.");
            Require(Actor(client, Guard) is { Space: 0 } target && target.MotionRevision == guardRevision &&
                (finishing || target.Health > 0), "The original guard disappeared or died before both players crossed.");
            if (offline == -1 && !update.Baseline && client.State == ClientState.Active &&
                clients[1 - index].State == ClientState.Active)
                Require(Actor(client, actors[1 - index]) is { Space: 0, Health: > 0 }, "An active seat lost its nearby teammate.");
            if (eastTicks[index] == 0 && Self(index).Position.X >= SeamX)
                eastTicks[index] = update.Tick;
        }

        async Task Cross(int index)
        {
            directions[index] = new(1, 0);
            await Until(() => Self(index).Position.X >= SeamX - 440, "approach the seam from west");
            directions[index] = default;
            await Ready(index, "crossing melee");
            Require(Self(index).Position.X < SeamX && SeesMarker(index, "west-marker"), "Crossing attack was sent outside west AOI.");
            var crossing = Send(index);
            directions[index] = new(1, 0);
            await Until(() => Self(index).Position.X >= PursuitStopX, "move east while the crossing attack is in flight");
            directions[index] = default;
            await Confirm(index, crossing, "crossing melee");
            await Until(() => eastTicks[index] > 0 && SeesMarker(index, "east-marker"), "east AOI reaching the crossing seat");
        }

        Task Ready(int index, string phase) =>
            Until(() => Self(index) is { AttackImpactTick: 0 } self && self.AttackReadyTick <= clients[index].LatestTick,
                $"seat {index} ready for {phase}");

        async Task Strike(int index, string phase)
        {
            await Ready(index, phase);
            await Confirm(index, Send(index), phase);
        }

        (ulong Sequence, int Hits, int Health) Send(int index)
        {
            Span<byte> payload = stackalloc byte[8];
            BinaryPrimitives.WriteUInt32LittleEndian(payload, Self(index).MotionRevision);
            BinaryPrimitives.WriteUInt32LittleEndian(payload[4..], Guard);
            var started = Stopwatch.GetTimestamp();
            Require(clients[index].TryQueueAction(1, payload, out var sequence) && sent[index].TryAdd(sequence, started),
                $"Seat {index} could not queue melee.");
            return (sequence, hits[index], Actor(clients[index], Guard)!.Value.Health);
        }

        Task Confirm(int index, (ulong Sequence, int Hits, int Health) strike, string phase) =>
            Until(() => confirmed[index].Contains(strike.Sequence) && hits[index] == strike.Hits + 1 &&
                clients.All(client => Actor(client, Guard) is { } target && target.Health < strike.Health), $"seat {index} confirming {phase}");

        async Task Until(Func<bool> predicate, string phase)
        {
            var watch = Stopwatch.StartNew();
            while (!predicate())
            {
                if (watch.Elapsed > TimeSpan.FromSeconds(15))
                    throw new TimeoutException($"{phase} timed out: " + string.Join(" / ", clients.Select((client, i) =>
                        $"seat {i} {client.State}, tick {client.LatestTick}, x {Actor(client, client.ActorId)?.Position.X}, " +
                        $"guard {Actor(client, Guard)?.Health}, hits {hits[i]}, hotspot {hotspotUpdates[i]}")));
                await Pump();
            }
        }

        Task Pump()
        {
            for (var i = 0; i < clients.Length; i++)
                if (offline != i)
                    PumpSeat(i);
            return Task.Delay(5, stop);
        }

        void PumpSeat(int i)
        {
            var client = clients[i];
            client.Update(directions[i]);
            Require(client.State is not (ClientState.Failed or ClientState.Disconnected),
                $"Seat {i} lost its real GNS connection: {client.Error} ({client.TransportReason}).");
            foreach (var receipt in client.Results)
            {
                Require(sent[i].Remove(receipt.Sequence, out var started), "Unknown or duplicate melee receipt.");
                EmitSoak(new { Event = "action", Room = forest.Id, Actor = actors[i], Epoch = epoch, receipt.Sequence, receipt.Tick,
                    ElapsedMs = elapsed.Elapsed.TotalMilliseconds,
                    DurationMs = Stopwatch.GetElapsedTime(started).TotalMilliseconds, Result = receipt.Code.ToString() });
                Require(receipt.Code == ResultCode.Applied && confirmed[i].Add(receipt.Sequence), "The authority rejected a planned melee attack.");
                applied[i]++;
            }
            foreach (var notice in client.Events)
            {
                if (notice.Target != Guard)
                    continue;
                if (notice.Kind == 2 && notice.Source == client.ActorId && notice.Value > 0)
                    hits[i]++;
                if (notice.Kind == 4)
                {
                    Require(notice.Payload.Length == 8, "Missing guard defeat position.");
                    defeats[i].Add(new(BinaryPrimitives.ReadInt32LittleEndian(notice.Payload.Span),
                        BinaryPrimitives.ReadInt32LittleEndian(notice.Payload.Span[4..])));
                }
            }
        }

        async Task<T> WhilePlaying<T>(Task<T> work)
        {
            while (!work.IsCompleted)
                await Pump();
            return await work;
        }

        async Task<BackendLoot> WaitForDrop(SoakSeat seat)
        {
            var watch = Stopwatch.StartNew();
            while (watch.Elapsed < TimeSpan.FromSeconds(15))
            {
                if ((await seat.Api.ExplorationAsync(forest.Id, seat.Character, stop)).Drops is [var drop])
                    return drop;
                await Task.Delay(125, stop);
            }
            throw new TimeoutException("The guard's personal drop did not reach PostgreSQL.");
        }

        async Task<bool> RejectForeignDrop()
        {
            await ExpectCode("not_found", () => seats[1].Api.PickUpAsync(forest.Id, seats[1].Character, drops[0].Id, stop));
            return true;
        }
    }

    private static GameClient Connect(BackendClient api, BackendGrant grant)
    {
        var node = grant.Room.Node;
        var client = new GameClient(new ClientOptions
        {
            AllowDirectIp = node.DirectIp,
            ExpectedUdpHost = node.UdpIdentity,
            JoinTimeout = TimeSpan.FromSeconds(10),
            MapCollision = api.CreateMapCollision(grant.Map),
        });
        client.Connect(node.Udp, grant.Room.Id, grant.GetTicketBytes());
        return client;
    }

    private static readonly JsonSerializerOptions SoakJson = new() { PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower };
    private static void EmitSoak<T>(T data) => Console.WriteLine("MIXED_SOAK " + JsonSerializer.Serialize(data, SoakJson));

    private static BackendClient SoakBackend(string origin, string? release, byte[]? tlsPin)
    {
        if (tlsPin is null)
            return new(origin, release);
        if (new Uri(origin).Scheme != Uri.UriSchemeHttps)
            throw new ArgumentException("An explicit TLS pin requires HTTPS on both acceptance origins.");
        return new(origin, release, new HttpClientHandler
        {
            ServerCertificateCustomValidationCallback = (request, certificate, _, errors) =>
            {
                if (certificate is null || request.RequestUri is not { } uri ||
                    !CryptographicOperations.FixedTimeEquals(certificate.GetCertHash(HashAlgorithmName.SHA256), tlsPin) ||
                    !certificate.MatchesHostname(uri.IdnHost, allowWildcards: false, allowCommonName: false))
                    return false;
                if (errors == SslPolicyErrors.None)
                    return true;
                // Rebuild trust with the pinned staging certificate alone. A system chain may also
                // classify an unknown local certificate as explicitly distrusted on some hosts.
                using var pinned = new X509Chain();
                pinned.ChainPolicy.TrustMode = X509ChainTrustMode.CustomRootTrust;
                pinned.ChainPolicy.CustomTrustStore.Add(certificate);
                pinned.ChainPolicy.RevocationMode = X509RevocationMode.NoCheck;
                pinned.ChainPolicy.DisableCertificateDownloads = true;
                pinned.ChainPolicy.ApplicationPolicy.Add(new Oid("1.3.6.1.5.5.7.3.1")); // TLS server authentication
                var trusted = pinned.Build(certificate);
                if (!trusted)
                    Console.Error.WriteLine($"Pinned HTTPS certificate failed its local chain check ({errors}): " +
                        string.Join(", ", pinned.ChainStatus.Select(status => status.Status)));
                return trusted;
            },
        });
    }

    private sealed class SoakSeat(string entry, string readback, string? release, byte[]? tlsPin, int index) : IDisposable
    {
        private readonly BackendClient _reader = SoakBackend(readback, release, tlsPin);
        internal BackendClient Api { get; } = SoakBackend(entry, release, tlsPin);
        internal string Character { get; private set; } = "";

        internal async Task Prepare(CancellationToken stop)
        {
            var username = Guid.NewGuid().ToString("N");
            var password = Guid.NewGuid().ToString("N");
            var name = $"Soak explorer {index + 1}";
            await Api.RegisterAsync(username, name, password, stop: stop);
            await Api.LoginAsync(username, password, stop);
            await _reader.LoginAsync(username, password, stop);
            Character = index == 0 ? (await Api.PlayerSaveAsync(stop)).ProtagonistId
                : (await Api.CreateCharacterAsync(name + " fighter", "seam-bravo", stop)).Id;
        }

        internal async Task VerifySave(int round, CancellationToken stop)
        {
            var profile = (await _reader.CharactersAsync(stop)).Single(item => item.Id == Character);
            var bag = await _reader.InventoryAsync(Character, stop);
            var data = profile.Save!.Data;
            var point = data.GetProperty("positions").GetProperty("expedition");
            Require(profile.Id == Character && (!data.TryGetProperty("experience", out var experience) || experience.GetInt64() == 0) &&
                point.GetProperty("x").GetInt32() < SeamX &&
                bag.Items is [{ Key: "seam-mark", Quantity: var quantity }] && quantity == round,
                $"Seat {index} durable readback disagrees with the expected single reward per round.");
        }

        public void Dispose()
        {
            Api.Dispose();
            _reader.Dispose();
        }
    }
}
