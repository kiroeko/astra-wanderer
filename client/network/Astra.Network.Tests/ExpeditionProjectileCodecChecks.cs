using System.Buffers.Binary;
using System.Text.Json;
using Astra.Network;
using Google.Protobuf;
using ResultCode = Astra.Network.Wire.ResultCode;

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
        var skills = JsonSerializer.Deserialize<BackendRangedSkills>("""
            {"ordinary":{"speed":18000,"lifetime_ms":500,"cooldown_ms":1000,"charge_ms":0,"damage":24},
             "charged":{"speed":24000,"lifetime_ms":6000,"cooldown_ms":8000,"charge_ms":1000,"damage":55}}
            """, new JsonSerializerOptions { PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower })!;
        Require(skills.Ordinary.LifetimeTicks(61) == 31 && skills.Charged.LifetimeTicks(61) == 366 &&
            skills.Charged.ChargeTicks(61) == 61 && skills.Charged.CooldownTicks(61) == 488 && skills.Charged.Damage == 55 &&
            ExplorationProjectiles.TryPreviewBowStep(skills.Ordinary, 60, new(1, 0), out step) && step == new Position(300, 0),
            "Configured ranged skill values did not control the local preview at the room's tick rate.");

        var snapshot = new Astra.Network.Wire.Snapshot { Tick = 121 };
        snapshot.Actors.Add(new Astra.Network.Wire.Actor { Id = 17 });
        snapshot.Actors.Add(new Astra.Network.Wire.Actor
        {
            Id = 18,
            Data = new Astra.Network.Gameplay.View { ChargedBow = true, ChargedReleaseTick = 150, RangedDamageBonus = 7 }.ToByteString(),
        });
        snapshot.Actors.Add(new Astra.Network.Wire.Actor
        {
            Id = 19,
            Data = new Astra.Network.Gameplay.View { ChargedBow = true, ChargedReadyTick = 175 }.ToByteString(),
        });
        Require(SnapshotFrame.FromWire(snapshot).Actors is
            [{ CanUseChargedBow: false, RangedDamageBonus: 0 },
                { CanUseChargedBow: true, ChargedReleaseTick: 150, ChargedReadyTick: 0, RangedDamageBonus: 7 },
                { CanUseChargedBow: true, ChargedReleaseTick: 0, ChargedReadyTick: 175 }],
            "The actor baseline lost template capability, ranged damage, current charge time, or cooldown for a resumed client.");

        var cooldown = new ExpeditionBowCooldown();
        cooldown.Start(20, issuedTick: 100, cooldownTicks: 3);
        Require(cooldown.ReadyTick == 103, "The next ordinary shot waited for a network receipt or ignored local cooldown.");
        cooldown.Start(21, issuedTick: 103, cooldownTicks: 3);
        cooldown.Start(22, issuedTick: 106, cooldownTicks: 3);
        cooldown.Resolve(new(21, 105, ResultCode.Rejected), cooldownTicks: 3);
        Require(cooldown.ReadyTick == 109, "Rejecting one shot canceled the cooldown of a different pending shot.");
        cooldown.Resolve(new(22, 108, ResultCode.Applied), cooldownTicks: 3);
        cooldown.Resolve(new(20, 104, ResultCode.Applied), cooldownTicks: 3);
        Require(cooldown.ReadyTick == 111, "Reordered receipts let a confirmed cooldown move backwards.");
        cooldown.Start(23, issuedTick: 111, cooldownTicks: 3);
        cooldown.Resolve(new(23, 115, ResultCode.Expired), cooldownTicks: 3);
        Require(cooldown.ReadyTick == 111, "An expired shot consumed a cooldown.");
        cooldown.Start(24, issuedTick: 116, cooldownTicks: 3);
        cooldown.ClearPending();
        Require(cooldown.ReadyTick == 111, "A revision change retained a pending cooldown or discarded a confirmed one.");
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
        ActorState[] guards = [target with { Health = 50, Position = new(550, 0), Space = 0, Id = 1u << 31 }];
        Require(!CombatPreview.TryBowImpact(default, new(1_000, 0), guards, 1u << 31, 0.2, out _) &&
            CombatPreview.TryBowImpact(default, new(1_000, 0), guards, 1u << 31, 1, out var bowImpact) &&
            bowImpact.Impact == new HitPreview(24, false) && bowImpact.Fraction == 0.37 &&
            CombatPreview.TryBowImpact(default, new(1_000, 0), guards, 1u << 31, 1, skills.Charged.Damage, out bowImpact) &&
            bowImpact.Impact == new HitPreview(55, true),
            "An arrow preview crossed terrain or used the wrong skill damage to estimate a lethal hit.");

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
        var command = new PredictionOrigin(17, PredictionStream.Action, 13, 0);
        var canceled = new WorldNotice(123, 0, 42, 17, 0, 0, default) { Origin = command };
        Require(canceled.TryReadChargeCancellation(out var matched) && matched == command &&
            !(canceled with { Unreliable = true }).TryReadChargeCancellation(out _) &&
            !(canceled with { Origin = null }).TryReadChargeCancellation(out _) &&
            !(canceled with { Payload = new byte[1] }).TryReadChargeCancellation(out _),
            "A cancellation lost its originating charge or accepted a malformed notice.");
        Console.WriteLine("Expedition projectile anchors and scoped effects passed.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
