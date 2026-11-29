using System.Runtime.InteropServices;
using Astra.Network;

internal static class CollisionPredictionChecks
{
    internal static void Run()
    {
        var map = new BackendMap("test", "Prediction test", new(new(-1_000_000, -1_000_000), new(1_000_000, 1_000_000)),
            default, false, 100,
            [new(new(-99, -22), new(-96, -11)), new(new(-105, -20), new(-100, -10)), new(new(200, 20), new(220, 60))]);
        var index = new NativeTransport.MapCollisionIndex(map);
        var actor = default(ActorState) with { Position = new(-120, -15), MoveUnitsPerTick = 30 };
        var blockers = index.BlockersFor(actor, new(1, 0), out var count);
        Require(count == 2, "The negative crossing must see both local rectangles and deduplicate the border collider.");
        var coordinates = MemoryMarshal.Cast<NativeTransport.NativeMapRect, int>(blockers.AsSpan(0, (int)count));
        Require(coordinates.SequenceEqual([-99, -22, -96, -11, -105, -20, -100, -10]),
            "The indexed candidates must retain native authored collision order.");

        var repeated = index.BlockersFor(actor with { Position = new(-119, -15) }, new(1, 0), out count);
        Require(count == 2 && ReferenceEquals(repeated, blockers), "A prediction in the same cells should reuse the candidate buffer.");
        var empty = index.BlockersFor(actor with { Position = new(0, 0) }, new(1, 1), out count);
        Require(count == 0 && ReferenceEquals(empty, blockers), "A new empty envelope must not reuse a stale candidate count.");
        index.BlockersFor(actor with { Position = new(-1_000_000, -1_000_000), MoveUnitsPerTick = int.MaxValue },
            new(1, 1), out count);
        Require(count == 3, "A long step over sparse cells should query every intersected blocker once.");
        Console.WriteLine("Prediction collision grid, negative cells and sparse path queries passed.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
