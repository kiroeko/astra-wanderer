using System.Buffers.Binary;
using Astra.Network;

internal static class ExpeditionProjectileCodecChecks
{
    internal static void Run()
    {
        var key = new RoomRecordKey(ExplorationProjectiles.Collection, "7");
        var anchor = new byte[32];
        BinaryPrimitives.WriteUInt64LittleEndian(anchor, 120);
        BinaryPrimitives.WriteUInt64LittleEndian(anchor.AsSpan(8), 125);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(16), -3);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(20), 4);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(24), 100);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(28), -20);
        Require(ExplorationProjectiles.TryReadProjectile(key, anchor, out var flight) &&
            flight.Id == 7 && flight.SampleAt(119) == (-3, 4) && flight.SampleAt(122.5) == (247, -46) &&
            flight.SampleAt(140) == (497, -96), "A late projectile baseline did not describe the current trajectory.");
        Require(!ExplorationProjectiles.TryReadProjectile(key, anchor.AsSpan(0, 31), out _) &&
            !ExplorationProjectiles.TryReadProjectile(new RoomRecordKey("portals", "7"), anchor, out _) &&
            !ExplorationProjectiles.TryReadProjectile(key with { Id = "0" }, anchor, out _),
            "A malformed or unrelated record was accepted as a projectile baseline.");

        var path = new byte[25];
        BinaryPrimitives.WriteUInt64LittleEndian(path, 7);
        BinaryPrimitives.WriteInt32LittleEndian(path.AsSpan(8), -3);
        BinaryPrimitives.WriteInt32LittleEndian(path.AsSpan(16), 45);
        path[24] = (byte)ProjectileStop.Blocked;
        var visual = new WorldNotice(122, 0, 40, 0, 0, 0, path);
        Require(visual.TryReadProjectileTrace(out var trace) && trace ==
            new ExpeditionProjectileTrace(7, new Position(-3, 0), new Position(45, 0), ProjectileStop.Blocked),
            "The projected effect did not stop at the authority's contact.");
        Require(!visual.TryReadProjectileResult(out _), "An observer effect was treated as a private result.");

        var response = new byte[13];
        BinaryPrimitives.WriteUInt64LittleEndian(response, 7);
        BinaryPrimitives.WriteUInt32LittleEndian(response.AsSpan(8), 1u << 31);
        response[12] = (byte)ProjectileStop.Hit;
        var privateNotice = new WorldNotice(122, 1, 41, 0, 0, 0, response);
        Require(privateNotice.TryReadProjectileResult(out var outcome) &&
            outcome == new ExpeditionProjectileResult(7, 1u << 31, ProjectileStop.Hit), "The owner lost its hit result.");
        response[12] = (byte)ProjectileStop.Expired;
        Require(!privateNotice.TryReadProjectileResult(out _), "An expired projectile cannot contain a hit target.");
        Console.WriteLine("Expedition projectile anchors and scoped effects passed.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
