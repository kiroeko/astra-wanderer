using System.Buffers.Binary;
using System.Diagnostics;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static class NineCellNeighborhood
{
    private readonly record struct Area(int Floor, int X, int Z)
    {
        internal bool Sees(Area other) =>
            Floor == other.Floor && Math.Abs(X - other.X) <= 1 && Math.Abs(Z - other.Z) <= 1;

        internal IEnumerable<Area> Cells()
        {
            for (int x = X - 1; x <= X + 1; x++)
                for (int z = Z - 1; z <= Z + 1; z++)
                    yield return new(Floor, x, z);
        }

        internal int Key(int field) => ((Floor * 16 + X + 6) * 16 + Z + 6) * 32 + field;
    }

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var home = new Area(0, -1, -1);
        var remote = new Area(0, 4, 1);
        var eastEdge = home with { X = 1 };
        var northEdge = home with { Z = 1 };
        var pulseCells = new[] { home, eastEdge, northEdge, remote, home with { Floor = 1 }, remote with { Floor = 1 } }
            .SelectMany(a => a.Cells()).Distinct().ToArray();
        var latestPulse = new Dictionary<Area, ulong>();
        var clients = Enumerable.Range(0, 64).Select(_ => new GameClient(new() { AllowDirectIp = true })).ToArray();
        var locations = Enumerable.Range(0, 64).Select(i => i switch {
            < 56 => home, 56 => eastEdge, 57 => northEdge, < 60 => remote, _ => home with { Floor = 1 },
        }).ToArray();
        var heard = clients.Select(_ => new HashSet<(ulong Tick, int Key)>()).ToArray();
        var expectedSounds = clients.Select(_ => new HashSet<(ulong Tick, int Key)>()).ToArray();
        var traveller = clients[0];
        MoveDirection movement = default;
        try
        {
            for (var i = 0; i < clients.Length; i++)
                clients[i].Connect(address, "districts", [(byte)i]);
            Until(() => clients.All(c => c.RecordsReady) && ActorSetsMatch(), "64 nine-cell baselines");
            CheckEveryView();
            var joinedTick = traveller.LatestTick;
            Until(() => traveller.LatestTick >= joinedTick + 66, "one complete hotspot metrics window");
            for (var i = 0; i < 8; i++) Pulse();

            for (var i = 0; i < 2; i++)
            {
                Cross(new(1, 0), home with { X = 0 });
                Cross(new(-1, 0), home);
                Cross(new(0, 1), home with { Z = 0 });
                Cross(new(0, -1), home);
            }
            Travel(2, remote);
            Pulse();
            Travel(3, remote with { Floor = 1 });
            Pulse();
            Travel(4, home);
            CheckEveryView();
            Console.WriteLine("64 real UDP clients, 56 in one cell. Ten pulses verified 5,760 localized SDK notices " +
                "against their source ticks. Eight edge crossings, a distant teleport, floor change and return verified.");
        }
        finally { foreach (var client in clients) client.Dispose(); }

        void Pulse()
        {
            var tick = Command(1);
            foreach (var cell in pulseCells) latestPulse[cell] = tick;
            for (var i = 0; i < clients.Length; i++)
                foreach (var cell in locations[i].Cells())
                    expectedSounds[i].Add((tick, cell.Key(0)));
            Until(() => clients.All(c => c.RecordsTick == tick) &&
                heard.Select((events, i) => events.Count >= expectedSounds[i].Count).All(ready => ready), "nine events on every seat");
            CheckEveryView();
        }

        void Cross(MoveDirection direction, Area destination)
        {
            var prior = traveller.Records.ToDictionary();
            locations[0] = destination;
            movement = direction;
            Until(() =>
            {
                foreach (var actor in traveller.LatestActors)
                    if (actor.Id == traveller.ActorId)
                        return (direction.X == 0 ? actor.Position.Z * direction.Z : actor.Position.X * direction.X) >= 80 &&
                            HasArea(traveller, destination);
                return false;
            }, "walking across the coordinate-zero boundary");
            movement = default;
            Until(ActorSetsMatch, "traveller and stationary boundary witness seeing each other enter or leave range");
            var shared = 0;
            foreach (var (key, data) in prior)
                if (traveller.Records.TryGetValue(key, out var current))
                {
                    Require(current.Equals(data), "A shared field was replaced on an adjacent-cell crossing.");
                    shared++;
                }
            Require(shared == 192, $"Expected 192 shared fields on boundary crossing, got {shared}.");
            CheckView(0);
        }

        void Travel(uint kind, Area destination)
        {
            var tick = Command(kind);
            locations[0] = destination;
            Until(() => traveller.RecordsTick == tick && HasArea(traveller, destination) && ActorSetsMatch(),
                "authoritative teleport and actor visibility");
            CheckEveryView();
        }

        ulong Command(uint kind)
        {
            Require(traveller.TryQueueAction(kind, [], out var sequence), "Unable to queue a district action.");
            ulong applied = 0;
            Until(() =>
            {
                foreach (var receipt in traveller.Results)
                    if (receipt.Sequence == sequence)
                    {
                        Require(receipt.Code == ResultCode.Applied, $"District action rejected: {receipt.Code}.");
                        applied = receipt.Tick;
                        return true;
                    }
                return false;
            }, "district action receipt");
            return applied;
        }

        bool ActorSetsMatch()
        {
            for (var i = 0; i < clients.Length; i++)
            {
                var actors = clients[i].LatestActors;
                var local = locations[i];
                if (actors.Length != locations.Count(local.Sees)) return false;
                var ids = actors.ToArray().Select(a => a.Id).ToHashSet();
                for (var j = 0; j < clients.Length; j++)
                    if (ids.Contains(clients[j].ActorId) != local.Sees(locations[j])) return false;
                if (ids.Count != actors.Length) return false;
            }
            return true;
        }

        void CheckEveryView()
        {
            for (var i = 0; i < clients.Length; i++) CheckView(i);
        }

        void CheckView(int i)
        {
            var client = clients[i];
            Require(client.Records.Count == 288, $"Seat {i} has an incomplete neighborhood.");
            foreach (var cell in locations[i].Cells())
                for (var field = 0; field < 32; field++)
                {
                    var key = new RoomRecordKey("district", cell.Key(field).ToString());
                    var expected = field == 0 ? latestPulse.GetValueOrDefault(cell) : 0;
                    if (!client.Records.TryGetValue(key, out var value) || value.Length != 8 ||
                        BinaryPrimitives.ReadUInt64LittleEndian(value.Span) != expected)
                        throw new InvalidOperationException($"Incorrect field {key} on seat {i}.");
                }
            Require(heard[i].SetEquals(expectedSounds[i]), $"Unexpected, missed or replayed sound on seat {i}.");
        }

        static bool HasArea(GameClient client, Area area) => area.Cells().All(
            cell => client.Records.ContainsKey(new("district", cell.Key(0).ToString())));

        void Until(Func<bool> done, string phase)
        {
            var timer = Stopwatch.StartNew();
            while (!done())
            {
                if (timer.Elapsed.TotalSeconds > 10)
                    throw new TimeoutException($"{phase}: active={clients.Count(c => c.State == ClientState.Active)} " +
                        $"recordsReady={clients.Count(c => c.RecordsReady)}, moverTick={traveller.LatestTick} " +
                        $"recordTick={traveller.RecordsTick}, moverKeys={traveller.Records.Count}, visible actors " +
                        $"home={traveller.LatestActors.Length} distant={clients[56].LatestActors.Length} upper={clients[60].LatestActors.Length}.");
                for (var i = 0; i < clients.Length; i++)
                {
                    var client = clients[i];
                    client.Update(i == 0 ? movement : default);
                    Require(client.State is not (ClientState.Failed or ClientState.Disconnected), $"Seat {i}: {client.State} {client.Error}.");
                    foreach (var item in client.Events)
                        Require(item.Kind == 1 && heard[i].Add((item.Tick, item.Value)), $"Duplicate or unknown sound on seat {i}.");
                }
                Thread.Sleep(2);
            }
        }
    }

    private static void Require(bool valid, string message)
    {
        if (!valid) throw new InvalidOperationException(message);
    }
}
