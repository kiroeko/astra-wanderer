using System.Diagnostics;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static class RegionalDoors
{
    private const int DoorsPerCell = 80, West = 31, East = 32;
    private const uint OpenDoor = 7, ChimeDoor = 9;
    private const uint Opened = 8, Pulse = 9, Chimed = 10;

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true, RoomIdleTimeout = TimeSpan.FromSeconds(2) };
        using var west = new GameClient(options);
        using var east = new GameClient(options);
        var traveller = new View(west, West);
        var resident = new View(east, East);
        var westNotices = new Dictionary<(uint Kind, int Value), ulong>();
        var eastNotices = new Dictionary<(uint Kind, int Value), ulong>();
        var activeEast = false;
        var offlineWest = false;
        var expectWestTimeout = false;
        var move = new MoveDirection();
        west.Connect(address, "door-map", "west"u8);
        Until(() => traveller.PendingBaselines == 1, "starting the first paged baseline");
        var firstActor = west.ActorId;
        var firstEpoch = west.Epoch;
        expectWestTimeout = true;
        Until(() => west.RoomTimedOut && west.State == ClientState.Disconnected, "room timeout during the interrupted baseline");
        expectWestTimeout = false;
        Require(!west.RecordsReady && traveller.Baselines == 0, "The interrupted baseline was already committed.");
        west.Reconnect();
        Until(() => traveller.Cell == West, "west baseline");
        Require(west.ActorId == firstActor && west.Epoch == firstEpoch, "Resuming a partial baseline replaced the seat.");
        east.Connect(address, "door-map", "east"u8);
        activeEast = true;
        Until(() => resident.Cell == East, "east baseline");
        Require(!Open(west, West, 0) && !Open(east, East, 0), "Initial doors were already open.");
        var westTick = west.RecordsTick;
        Command(east, OpenDoor, East, 0, ResultCode.Applied);
        Until(() => eastNotices.ContainsKey(Notice(Opened, East, 0)), "opening the east resident's door");
        Require(west.RecordsTick == westTick && !Open(west, West, 0), "The distant east toggle changed the west view.");
        Command(west, OpenDoor, East, 1, ResultCode.Rejected);
        Command(west, OpenDoor, West, 0, ResultCode.Applied);
        Until(() => westNotices.ContainsKey(Notice(Opened, West, 0)), "opening the west door");

        Cross(East);
        Until(() => westNotices.ContainsKey(Notice(Opened, East, 3)) && westNotices.ContainsKey(Notice(Chimed, East, 0)),
            "catching up state-dependent notices emitted during the region transfer");
        Require(westNotices[Notice(Opened, East, 3)] < westNotices[Notice(Pulse, East, 0)] &&
            westNotices[Notice(Pulse, East, 0)] == westNotices[Notice(Chimed, East, 0)],
            "The state-dependent lane lost an older event or detached a mixed batch from its source tick.");
        Require(Open(west, East, 0) && !Open(west, East, 1), "Crossing did not load the current east doors.");
        Command(west, OpenDoor, East, 1, ResultCode.Applied);
        Until(() => westNotices.ContainsKey(Notice(Opened, East, 1)) && eastNotices.ContainsKey(Notice(Opened, East, 1)),
            "two local observers of a door change");

        var actor = west.ActorId;
        var epoch = west.Epoch;
        var token = west.CopyResumeToken();
        west.Disconnect();
        offlineWest = true;
        Command(east, OpenDoor, East, 2, ResultCode.Applied);
        Until(() => eastNotices.ContainsKey(Notice(Opened, East, 2)), "resident opening a door during a teammate's absence");
        west.Reconnect();
        offlineWest = false;
        Until(() => traveller.Baselines == 2, "regional resume");
        Require(west.ActorId == actor && west.Epoch == epoch && west.CopyResumeToken().SequenceEqual(token) &&
            Open(west, East, 0) && Open(west, East, 1) && Open(west, East, 2) && Open(west, East, 3),
            "Resume lost the seat or the latest doors.");
        Cross(West);
        Require(Open(west, West, 0) && resident.Cell == East && resident.Baselines == 1 &&
            traveller.PendingBaselines == 3 && resident.PendingBaselines == 1,
            "Returning west lost the previous door update or reset the resident's view.");
        LeaveBeforeFenceRelease();
        var shared = new[] { Notice(Opened, East, 1), Notice(Opened, East, 3), Notice(Pulse, East, 0), Notice(Chimed, East, 0) };
        Require(westNotices.Keys.ToHashSet().SetEquals(shared.Concat([Notice(Opened, West, 0), Notice(Pulse, West, 0), Notice(Chimed, West, 0)])),
            $"Unexpected traveller notice history: {string.Join(", ", westNotices.Keys)}.");
        Require(eastNotices.Keys.ToHashSet().SetEquals(shared.Concat([Notice(Opened, East, 0), Notice(Opened, East, 2), Notice(Opened, East, 4)])),
            $"Unexpected resident notice history: {string.Join(", ", eastNotices.Keys)}.");
        Console.WriteLine("Two SDK clients verified 320 complete fields per region, record-gated door sounds, " +
            "a no-diff chime, control traffic during stalled crossings, leaving the audience and recovery without old sounds.");

        void Cross(int destination)
        {
            traveller.Next = destination;
            move = new(destination == East ? 1 : -1, 0);
            if (destination == East)
            {
                Until(() => ActorX(east, west.ActorId) >= 32 && ActorX(west, west.ActorId) >= 128,
                    "both clients receiving new actor snapshots while crossing pages are stalled");
                move = default;
                Require(traveller.Cell == West, "The traveller's old view was not retained during paging.");
                Command(east, OpenDoor, East, 3, ResultCode.Applied);
                Until(() => eastNotices.ContainsKey(Notice(Opened, East, 3)), "resident receiving the open record and sound");
                var residentTick = east.RecordsTick;
                Command(west, ChimeDoor, East, 0, ResultCode.Applied);
                Until(() => westNotices.ContainsKey(Notice(Pulse, East, 0)), "later immediate event passing stalled pages");
                Require(traveller.Cell == West && !westNotices.ContainsKey(Notice(Opened, East, 3)) &&
                    !westNotices.ContainsKey(Notice(Chimed, East, 0)),
                    "A gated sound reached the traveller before the crossing records.");
                Until(() => eastNotices.ContainsKey(Notice(Chimed, East, 0)), "no-diff chime with the resident's committed view");
                Require(east.RecordsTick == residentTick, "A no-diff event manufactured a new record update.");
            }
            Until(() => traveller.Cell == destination &&
                (destination == East ? ActorX(west, west.ActorId) >= 128 : ActorX(west, west.ActorId) <= -256),
                "moving into cell " + destination);
            move = default;
            traveller.Expected = traveller.Next;
        }

        void LeaveBeforeFenceRelease()
        {
            traveller.Next = East;
            move = new(1, 0);
            Until(() => ActorX(east, west.ActorId) >= 32 && ActorX(west, west.ActorId) >= 128,
                "entering east again while its replacement view is stalled");
            move = default;
            Require(traveller.Cell == West, "The second crossing did not retain its old view while paging.");
            Command(east, OpenDoor, East, 4, ResultCode.Applied);
            Until(() => eastNotices.ContainsKey(Notice(Opened, East, 4)), "resident receives the second gated door sound");

            move = new(-1, 0);
            Until(() => ActorX(east, west.ActorId) <= -32 && ActorX(west, west.ActorId) <= -128,
                "leaving the sound's audience before releasing its pending view");
            move = default;
            Require(traveller.Cell == West, "The second crossing finished before the traveller left the audience.");
            Command(west, ChimeDoor, West, 0, ResultCode.Applied);
            Until(() => westNotices.ContainsKey(Notice(Chimed, West, 0)), "catching up the view and a second gated chime");
            Require(traveller.Cell == West && !westNotices.ContainsKey(Notice(Opened, East, 4)),
                "The second sound reached an observer who left its area before publication.");
        }

        void Command(GameClient player, uint action, int cell, int door, ResultCode expected)
        {
            Require(player.TryQueueAction(action, [(byte)cell, (byte)door], out var sequence), "Unable to send a door action.");
            Until(() =>
            {
                foreach (var result in player.Results)
                    if (result.Sequence == sequence)
                    {
                        Require(result.Code == expected, $"Door action {sequence}: expected {expected}, got {result.Code}.");
                        return true;
                    }
                return false;
            }, "authoritative door action " + sequence);
        }

        void Until(Func<bool> ready, string operation)
        {
            var timer = Stopwatch.StartNew();
            while (!ready())
            {
                if (timer.Elapsed.TotalSeconds > 7)
                    throw new TimeoutException($"{operation}: west={west.State} cell={traveller.Cell} east={east.State} cell={resident.Cell}");
                if (!offlineWest) Update(west, move, westNotices, expectWestTimeout);
                if (activeEast) Update(east, default, eastNotices);
                Thread.Sleep(4);
            }
        }
    }

    private static void Update(GameClient client, MoveDirection direction, Dictionary<(uint, int), ulong> notices,
        bool expectTimeout = false)
    {
        client.Update(direction);
        foreach (var sound in client.Events)
        {
            Require(sound.Kind is Opened or Pulse or Chimed && sound.Source == 0 && sound.Target == 0 &&
                sound.Index == (sound.Kind == Chimed ? 1 : 0) && notices.TryAdd((sound.Kind, sound.Value), sound.Tick),
                $"Unexpected, reordered or repeated door notice {sound}.");
            if (sound.Kind != Pulse)
            {
                var cell = sound.Value >> 8;
                var door = sound.Value & 255;
                Require(client.RecordsReady && client.Records.Count == DoorsPerCell * 4 &&
                    client.Records.TryGetValue(OpenKey(cell, door), out var open) && open.Span is [1],
                    $"Door notice {cell}/{door} was observable before its complete state.");
            }
        }
        Require(client.State is not (ClientState.Disconnected or ClientState.Failed) ||
            expectTimeout && client.RoomTimedOut && client.State == ClientState.Disconnected,
            $"Unexpected UDP disconnect: {client.Error} ({client.TransportReason})");
        Require(client.Records.Count is 0 or DoorsPerCell * 4, "Partial record pages escaped into the SDK's public view.");
    }

    private sealed class View
    {
        internal int Expected, Next, Baselines, PendingBaselines;
        internal int Cell = -1;

        internal View(GameClient client, int cell)
        {
            Expected = Next = cell;
            client.AuthorityUpdated += update =>
            {
                if (update.Stream == AuthorityStream.Snapshot && update.Baseline && !client.RecordsReady)
                    PendingBaselines++;
                if (update.Stream != AuthorityStream.Records) return;
                Require(client.RecordsReady && client.Records.Count == DoorsPerCell * 4 && update.Tick == client.RecordsTick,
                    "A partial door transaction was published.");
                var key = client.Records.Keys.First().Id;
                Cell = int.Parse(key.AsSpan(1, 2));
                Require(Cell == Expected || Cell == Next, $"Unexpected cell {Cell} for subscription {Expected} to {Next}.");
                for (var door = 0; door < DoorsPerCell; door++)
                {
                    var id = $"c{Cell:D2}-d{door:D2}.";
                    var open = client.Records[new("doors", id + "open")].Span;
                    var style = client.Records[new("doors", id + "style")].Span;
                    var district = client.Records[new("doors", id + "district")].Span;
                    var label = client.Records[new("doors", id + "description")].Span;
                    Require(open is [0 or 1] && style is [var index] && index == door % 4 &&
                        district is [var owner] && owner == Cell && label.Length == 920 &&
                        label.IndexOfAnyExcept((byte)('a' + door % 26)) < 0, "Mixed, truncated or corrupt door fields.");
                }
                if (update.Baseline) Baselines++;
            };
        }
    }

    private static (uint Kind, int Value) Notice(uint kind, int cell, int door) => (kind, cell << 8 | door);

    private static RoomRecordKey OpenKey(int cell, int door) => new("doors", $"c{cell:D2}-d{door:D2}.open");

    private static bool Open(GameClient client, int cell, int door) => client.Records[OpenKey(cell, door)].Span[0] == 1;

    private static int ActorX(GameClient client, uint id)
    {
        foreach (var actor in client.LatestActors)
            if (actor.Id == id) return actor.Position.X;
        throw new InvalidOperationException($"No authoritative position for actor {id}.");
    }

    private static void Require(bool valid, string message)
    {
        if (!valid) throw new InvalidOperationException(message);
    }
}
