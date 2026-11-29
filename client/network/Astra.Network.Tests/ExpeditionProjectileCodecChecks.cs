using System.Buffers.Binary;
using Astra.Network;

internal static class ExpeditionProjectileCodecChecks
{
    internal static void Run()
    {
        var key = new RoomRecordKey(ExplorationProjectiles.Collection, "7");
        var anchor = new byte[44];
        BinaryPrimitives.WriteUInt64LittleEndian(anchor, 120);
        BinaryPrimitives.WriteUInt64LittleEndian(anchor.AsSpan(8), 125);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(16), -3);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(20), 4);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(24), 100);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(28), -20);
        BinaryPrimitives.WriteUInt32LittleEndian(anchor.AsSpan(32), 17);
        BinaryPrimitives.WriteUInt64LittleEndian(anchor.AsSpan(36), 13);
        Require(ExplorationProjectiles.TryReadProjectile(key, anchor, out var flight) &&
            flight.Id == 7 && flight.MatchesLocalShot(17, 13) && !flight.MatchesLocalShot(18, 13) &&
            !flight.MatchesLocalShot(17, 14) && flight.SampleAt(119) == (-3, 4) && flight.SampleAt(122.5) == (247, -46) &&
            flight.SampleAt(140) == (497, -96), "A late projectile baseline did not describe the current trajectory.");
        Require(!ExplorationProjectiles.TryReadProjectile(key, anchor.AsSpan(0, 43), out _) &&
            !ExplorationProjectiles.TryReadProjectile(new RoomRecordKey("portals", "7"), anchor, out _) &&
            !ExplorationProjectiles.TryReadProjectile(key with { Id = "0" }, anchor, out _),
            "A malformed or unrelated record was accepted as a projectile baseline.");
        Require(ExplorationProjectiles.TryPreviewBowStep(60, new(-3, 4), out var step) && step == new Position(-240, 320) &&
            ExplorationProjectiles.TryPreviewBowStep(60, new(1, -1), out step) && step == new Position(282, -282) &&
            !ExplorationProjectiles.TryPreviewBowStep(60, default, out _), "Local bow prediction disagreed with integer launch rules.");
        var attacker = new ActorState(17, default, 1, 4, 80, 100, 100, 200, 0, 0)
            { AttackDamage = 10, AttackRange = 1_000, AttackWindupTicks = 6 };
        var target = attacker with { Id = 18, Health = 8 };
        Require(CombatPreview.TryMeleeImpact(attacker, default, target, new(600, 800), out var impact) &&
            impact == new HitPreview(10, true) && attacker.Health == 100 && target.Health == 8 &&
            !CombatPreview.TryMeleeImpact(attacker, default, target, new(600, 801), out _) &&
            !CombatPreview.TryMeleeImpact(attacker, default, target with { Space = 2 }, default, out _),
            "Local impact used out-of-range or separate-space state, or changed authoritative health.");
        BackendMapBlocker[] wall = [new(23, new(new(200, -10), new(225, 10)))];
        Require(CombatPreview.TerrainFraction(default, new(1_000, 0), wall) == 0.2 &&
            CombatPreview.TerrainFraction(new(0, 20), new(1_000, 20), wall) == 1 &&
            CombatPreview.TerrainFraction(new(1_000, 0), default, wall) == 0.775,
            "A local combat preview crossed the loaded wall or blocked a clear segment.");
        ActorState[] guards = [target with { Position = new(550, 0), Space = 0, Id = 1u << 31 }];
        Require(!CombatPreview.TryBowImpact(default, new(1_000, 0), guards, 1u << 31, 0.2, out _) &&
            CombatPreview.TryBowImpact(default, new(1_000, 0), guards, 1u << 31, 1, out var bowImpact) &&
            bowImpact.Impact.Fatal && bowImpact.Impact.Damage == 50 && bowImpact.Fraction == 0.37,
            "An arrow preview crossed terrain or failed to estimate a visible guard's lethal hit.");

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
