using System.Diagnostics;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static class RegionalDoors
{
    private const int DoorsPerCell = 80, West = 31, East = 32;

    internal static void Run(string address)
    {
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        var options = new ClientOptions { AllowDirectIp = true, RoomIdleTimeout = TimeSpan.FromSeconds(2) };
        using var west = new GameClient(options);
        using var east = new GameClient(options);
        var traveller = new View(west, West);
        var resident = new View(east, East);
        var westSounds = new HashSet<int>();
        var eastSounds = new HashSet<int>();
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
        Command(east, East, 0, ResultCode.Applied);
        Until(() => Open(east, East, 0), "opening the east resident's door");
        Require(west.RecordsTick == westTick && !Open(west, West, 0), "The distant east toggle changed the west view.");
        Command(west, East, 1, ResultCode.Rejected);
        Command(west, West, 0, ResultCode.Applied);
        Until(() => Open(west, West, 0), "opening the west door");

        Cross(East);
        Until(() => Open(west, East, 3), "catching up a door changed during the region transfer");
        Require(Open(west, East, 0) && !Open(west, East, 1), "Crossing did not load the current east doors.");
        Command(west, East, 1, ResultCode.Applied);
        Until(() => Open(west, East, 1) && Open(east, East, 1), "two local observers of a door change");

        var actor = west.ActorId;
        var epoch = west.Epoch;
        var token = west.CopyResumeToken();
        west.Disconnect();
        offlineWest = true;
        Command(east, East, 2, ResultCode.Applied);
        Until(() => Open(east, East, 2), "resident opening a door during a teammate's absence");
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
        Require(westSounds.SetEquals([West << 8, East << 8 | 1, East << 8 | 3]) &&
            eastSounds.SetEquals([East << 8, East << 8 | 1, East << 8 | 2, East << 8 | 3]),
            "A nearby sound was lost, a distant sound leaked, or a historical sound was replayed.");
        Console.WriteLine("Two SDK clients verified 320 complete fields per region, exclusive subscriptions, two crossings, " +
            "an interrupted baseline, a change during a paged crossing, same-seat recovery and localized transient sounds.");

        void Cross(int destination)
        {
            traveller.Next = destination;
            move = new(destination == East ? 1 : -1, 0);
            if (destination == East)
            {
                Until(() => ActorX(east, west.ActorId) >= 32 && ActorX(west, west.ActorId) >= 128,
                    "both clients receiving new actor snapshots while reliable crossing pages are stalled");
                Require(traveller.Cell == West, "The traveller's old view was not retained during paging.");
                Command(east, East, 3, ResultCode.Applied);
            }
            Until(() => traveller.Cell == destination &&
                (destination == East ? ActorX(west, west.ActorId) >= 256 : ActorX(west, west.ActorId) <= -256),
                "moving into cell " + destination);
            move = default;
            traveller.Expected = traveller.Next;
        }

        void Command(GameClient player, int cell, int door, ResultCode expected)
        {
            Require(player.TryQueueAction(7, [(byte)cell, (byte)door], out var sequence), "Unable to send a door action.");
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
                if (!offlineWest) Update(west, move, westSounds, expectWestTimeout);
                if (activeEast) Update(east, default, eastSounds);
                Thread.Sleep(4);
            }
        }
    }

    private static void Update(GameClient client, MoveDirection direction, HashSet<int> sounds, bool expectTimeout = false)
    {
        client.Update(direction);
        foreach (var sound in client.Events)
            Require(sound.Kind == 8 && sound.Source == 0 && sound.Target == 0 && sounds.Add(sound.Value),
                "Unexpected or repeated door sound.");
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

    private static bool Open(GameClient client, int cell, int door) =>
        client.Records[new("doors", $"c{cell:D2}-d{door:D2}.open")].Span[0] == 1;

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
