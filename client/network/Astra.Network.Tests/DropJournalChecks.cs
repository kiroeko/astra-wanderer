using System.Buffers.Binary;
using System.Diagnostics;
using System.Text.Json;
using Astra.Network;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static partial class ExplorationChecks
{
    // The fixture holds the beneficiaries' row locks until it kills the first host.
    internal static async Task RecoverDropsAsync(string origin)
    {
        using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(75));
        var stop = deadline.Token;
        GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
        using var first = new BackendClient(origin);
        using var second = new BackendClient(origin);
        var players = JsonSerializer.Deserialize<SeamPlayer[]>(Console.ReadLine()!, new JsonSerializerOptions(JsonSerializerDefaults.Web))!;
        var a = await LoginExplorer(first, players[0], stop);
        var b = await LoginExplorer(second, players[1], stop);
        var forest = await first.CreateRoomAsync("掉落慢写", "expedition", false, stop);
        using var player = Dial(first, await first.ReserveAsync(forest.Id, a.Id, stop));
        using var ally = Dial(second, await second.ReserveAsync(forest.Id, b.Id, stop));
        GameClient[] clients = [player, ally];
        await DriveUntil(() => Active(clients), () => Update(clients), stop);
        Console.WriteLine($"DROP_JOURNAL_SEATS {a.Id} {b.Id}");
        Require(await Console.In.ReadLineAsync(stop) == "fight", "Expected the fixture to lock the beneficiary rows.");
        var publicDeathPositions = new Position?[2];
        await DriveUntil(() => publicDeathPositions.All(value => value.HasValue) && clients.All(c => Actor(c, Guard) is { Health: 0 }), () =>
        {
            for (var i = 0; i < clients.Length; i++)
            {
                AttackGuard(clients[i]);
                foreach (var notice in clients[i].Events)
                {
                    if (notice.Kind != 4 || notice.Target != Guard) continue;
                    Require(notice.Payload.Length == 8, "Public defeat must contain only the two impact coordinates.");
                    publicDeathPositions[i] = new Position(BinaryPrimitives.ReadInt32LittleEndian(notice.Payload.Span),
                        BinaryPrimitives.ReadInt32LittleEndian(notice.Payload.Span[4..]));
                }
            }
        }, stop);
        Require(await Console.In.ReadLineAsync(stop) == "sql-blocked", "Expected the fixture to observe the waiting PostgreSQL writer.");
        var listings = await Task.WhenAll(first.ExplorationAsync(forest.Id, a.Id, stop),
            second.ExplorationAsync(forest.Id, b.Id, stop));
        Require(listings.All(list => list.Drops.Length == 0), "An uncommitted drop was exposed while PostgreSQL was locked.");

        var snapshots = new int[2];
        var buffs = new ulong[2];
        var confirmed = new bool[2];
        var before = clients.Select(c => (c.LatestTick, c.LastMoveAcknowledged,
            Position: Actor(c, c.ActorId)!.Value.Position)).ToArray();
        for (var i = 0; i < clients.Length; i++)
        {
            var index = i;
            clients[i].AuthorityUpdated += update => { if (update.Stream == AuthorityStream.Snapshot) snapshots[index]++; };
            var buff = new byte[4];
            BinaryPrimitives.WriteUInt32LittleEndian(buff, Actor(clients[i], clients[i].ActorId)!.Value.MotionRevision);
            Require(clients[i].TryQueueAction(2, buff, out buffs[i]), "The post-defeat buff request was not queued.");
        }
        var elapsed = Stopwatch.StartNew();
        await DriveUntil(() => elapsed.Elapsed >= TimeSpan.FromMilliseconds(1250), () =>
        {
            for (var i = 0; i < clients.Length; i++)
            {
                var client = clients[i];
                client.Update(new MoveDirection(1, 0));
                foreach (var receipt in client.Results)
                    confirmed[i] |= receipt.Sequence == buffs[i] && receipt.Code == ResultCode.Applied;
            }
        }, stop);
        for (var i = 0; i < clients.Length; i++)
        {
            var client = clients[i];
            var remote = Actor(clients[1 - i], client.ActorId);
            var advances = client.LatestTick - before[i].LatestTick;
            var moves = client.LastMoveAcknowledged - before[i].LastMoveAcknowledged;
            Require(confirmed[i] && snapshots[i] >= 12 && advances >= 40 && moves >= 12 &&
                remote is { } actor && actor.Position.X > before[i].Position.X,
                $"Seat {i} stalled while PostgreSQL was locked: ticks={advances}, snapshots={snapshots[i]}, moves={moves}, buff={confirmed[i]}.");
            var localBuff = AttackBuffOn(client, client.ActorId);
            var peerBuff = AttackBuffOn(clients[1 - i], client.ActorId);
            Require(localBuff is { ExpiresAtTick: > 0 } && localBuff == peerBuff &&
                localBuff.Value.IsActiveAt(client.LatestTick), "The two players did not observe the same active attack buff.");
            Console.WriteLine($"Seat {i+1}: {advances} ticks, {snapshots[i]} snapshots, {moves} acknowledged moves and a buff visible to both players in {elapsed.Elapsed.TotalSeconds:F2}s.");
        }
        Require((await first.InventoryAsync(a.Id, stop)).Items.Length == 0 &&
            (await second.InventoryAsync(b.Id, stop)).Items.Length == 0, "Unclaimed loot already entered inventory.");
        Console.WriteLine("DROP_JOURNAL_CRASH " + forest.Id);
        var restarted = await Console.In.ReadLineAsync(stop) ?? throw new EndOfStreamException("Expected restarted host URI.");
        player.Disconnect();
        ally.Disconnect();
        using var readerA = new BackendClient(restarted);
        using var readerB = new BackendClient(restarted);
        await readerA.LoginAsync(players[0].Username, players[0].Password, stop);
        await readerB.LoginAsync(players[1].Username, players[1].Password, stop);
        var newForest = await readerA.CreateRoomAsync("重启后的林地", "expedition", false, stop);
        Require(newForest.Id != forest.Id, "Recovery reused the original runtime room.");
        using var backA = Dial(readerA, await readerA.ReserveAsync(newForest.Id, a.Id, stop));
        using var backB = Dial(readerB, await readerB.ReserveAsync(newForest.Id, b.Id, stop));
        await DriveUntil(() => Active(backA, backB), () => Update(backA, backB), stop);
        var dropA = await FindDrop(readerA, newForest.Id, a.Id, backA, backB, stop);
        var dropB = await FindDrop(readerB, newForest.Id, b.Id, backA, backB, stop);
        Require(dropA.Id != dropB.Id && dropA.Position == dropB.Position && publicDeathPositions.All(p => p == dropA.Position),
            "Recovered personal drops did not match the publicly witnessed defeat position.");
        await ExpectCode("not_found", () => readerB.PickUpAsync(newForest.Id, b.Id, dropA.Id, stop));
        for (var i = 0; i < 2; i++)
        {
            var reader = i == 0 ? readerA : readerB;
            var character = i == 0 ? a.Id : b.Id;
            var drop = i == 0 ? dropA : dropB;
            var collector = i == 0 ? backA : backB;
            var partner = i == 0 ? backB : backA;
            const int arrivalDistance = 600;
            await DriveUntil(() => At(collector, drop.Position, arrivalDistance),
                () => { MoveTo(collector, drop.Position, arrivalDistance); partner.Update(); }, stop);
            var receipt = await reader.PickUpAsync(newForest.Id, character, drop.Id, stop);
            var retry = await reader.PickUpAsync(newForest.Id, character, drop.Id, stop);
            var bag = await reader.InventoryAsync(character, stop);
            Require(receipt == retry && receipt.Progress is { Level: 1, Experience: 0 } &&
                bag.Items is [{ Key: "forest-mark", Quantity: 1 }], "Recovered pickup did not settle exactly once.");
        }
        Console.WriteLine("Recovered two independent personal rewards through a new forest and verified exactly-once pickup.");
    }
}
