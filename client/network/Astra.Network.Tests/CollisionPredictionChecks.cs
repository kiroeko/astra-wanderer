using Astra.Network;

internal static class CollisionPredictionChecks
{
    internal static void Run()
    {
        var map = new BackendMap("test", "Prediction test", new(new(-1_000_000, -1_000_000), new(1_000_000, 1_000_000)),
            default, false, 100, new string('a', 64), PuzzleDoors: true);
        var first = new BackendMapBlocker(1, new(new(-99, -22), new(-96, -11)));
        var border = new BackendMapBlocker(2, new(new(-105, -20), new(-100, -10)), "gate");
        var east = new TaskCompletionSource<BackendMapBlocker[]>();
        var requests = new List<BackendMapCell>();
        using var stream = new MapCollisionStream(map, (cell, stop) =>
        {
            requests.Add(cell);
            return cell switch
            {
                { X: -2, Z: -1 } => Task.FromResult<BackendMapBlocker[]>([border]),
                { X: -1, Z: -1 } => east.Task.WaitAsync(stop),
                _ => Task.FromResult<BackendMapBlocker[]>([]),
            };
        });
        var actor = default(ActorState) with { Position = new(-120, -15), MoveUnitsPerTick = 30 };
        stream.Update(actor.Position, 0.1);
        stream.Update(actor.Position, 0.2);
        Require(requests.Count == 9 && requests[0] == new BackendMapCell(-2, -1),
            "Prefetch should request the local cell and its eight neighbors.");
        Require(!stream.TryReadSegment(actor.Position, new(-90, -15), out _) && stream.Move(actor, new(1, 0)) == actor.Position,
            "An unloaded tile must hold collision prediction, including across a negative boundary.");

        east.SetResult([first, border]);
        stream.Update(actor.Position, 0.3);
        Require(stream.TryReadSegment(actor.Position, new(-90, -15), out var blockers) && blockers.SequenceEqual([first, border]),
            "The loaded crossing must deduplicate the border collider in authored order.");
        Require(stream.TryReadSegment(new(-119, -15), new(-89, -15), out var repeated) && ReferenceEquals(repeated, blockers),
            "A prediction in the same ready cells should reuse the candidates.");
        stream.ApplyDoorRecords(new Dictionary<RoomRecordKey, ReadOnlyMemory<byte>>
        {
            [new("puzzle.open-doors", "2.0")] = "gate"u8.ToArray(),
            [new("puzzle.open-doors", "2.1")] = "gate"u8.ToArray(),
        });
        Require(stream.TryReadSegment(actor.Position, new(-90, -15), out var afterOpening) && afterOpening.SequenceEqual([first]) &&
            stream.VisibleBlockers.SequenceEqual([first]),
            "An authoritative open record must invalidate cached crossing geometry on the same cells.");
        stream.ApplyDoorRecords(null);
        Require(stream.TryReadSegment(actor.Position, new(-90, -15), out var afterReset) && afterReset.SequenceEqual([first, border]),
            "A fresh room must obtain its own door state before predictions enter a door.");
        Require(!stream.TryReadSegment(new(-500_000, -500_000), new(500_000, 500_000), out _),
            "A long sweep must not predict over unknown tiles.");

        var arrival = new Position(400, 400);
        stream.Update(arrival, 0.4);
        stream.Update(arrival, 0.5);
        Require(stream.VisibleBlockers.Count == 0 && requests.Count == 18 &&
            !stream.TryReadSegment(actor.Position, new(-90, -15), out _) && stream.TryReadSegment(arrival, arrival, out _),
            "A remote landing must switch the ready neighborhood and evict the old one.");
        Console.WriteLine("Collision streaming prefetch, cold prediction, signed cells, authored order and teleport passed.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
