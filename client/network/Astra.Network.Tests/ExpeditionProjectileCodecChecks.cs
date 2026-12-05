using System.Buffers.Binary;
using System.Text.Json;
using Astra.Network;
using Google.Protobuf;
using ResultCode = Astra.Network.Wire.ResultCode;

internal static class ExpeditionProjectileCodecChecks
{
    internal static void Run()
    {
        var key = new RoomRecordKey(ProjectileTrajectories.Collection, "7");
        var anchor = new byte[48];
        BinaryPrimitives.WriteUInt64LittleEndian(anchor, 120);
        BinaryPrimitives.WriteUInt64LittleEndian(anchor.AsSpan(8), 125);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(16), -3);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(20), 4);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(24), 100);
        BinaryPrimitives.WriteInt32LittleEndian(anchor.AsSpan(28), -20);
        BinaryPrimitives.WriteUInt32LittleEndian(anchor.AsSpan(32), 17);
        BinaryPrimitives.WriteUInt64LittleEndian(anchor.AsSpan(36), 13);
        BinaryPrimitives.WriteUInt32LittleEndian(anchor.AsSpan(44), 27);
        Require(ProjectileTrajectories.TryReadTrajectory(key, anchor, out var flight) &&
            flight.Id == 7 && flight.Action == 27 && flight.MatchesAction(17, 13) && !flight.MatchesAction(18, 13) &&
            !flight.MatchesAction(17, 14) && flight.SampleAt(119) == (-3, 4) && flight.SampleAt(122.5) == (247, -46) &&
            flight.SampleAt(140) == (497, -96), "A late projectile baseline did not describe the current trajectory.");
        Require(!ProjectileTrajectories.TryReadTrajectory(key, anchor.AsSpan(0, 44), out _) &&
            !ProjectileTrajectories.TryReadTrajectory(new RoomRecordKey("portals", "7"), anchor, out _) &&
            !ProjectileTrajectories.TryReadTrajectory(key with { Id = "0" }, anchor, out _),
            "A malformed or unrelated record was accepted as a projectile baseline.");
        var track = new ProjectileTrack(flight, observedAtTick: 122);
        track.Update(flight with { AnchorTick = 123, Position = new(297, -56), Step = new(0, 50) });
        track.Update(flight);
        Require(track.TrySampleAt(120, out var sample) && sample == new ProjectileSample(197, -36, flight.Step) &&
            track.TrySampleAt(122.5, out sample) && sample == new ProjectileSample(247, -46, flight.Step) &&
            track.TrySampleAt(123.5, out sample) && sample == new ProjectileSample(297, -31, new(0, 50)) &&
            !track.TrySampleAt(125, out _), "Visibility entered before its baseline, or a motion change used the wrong segment.");
        Require(ProjectileTrajectories.TryLinearStep(24_000, 60, new(-3, 4), out var step) && step == new Position(-240, 320) &&
            ProjectileTrajectories.TryLinearStep(24_000, 60, new(1, -1), out step) && step == new Position(282, -282) &&
            !ProjectileTrajectories.TryLinearStep(24_000, 60, default, out _), "Local prediction disagreed with integer launch rules.");
        var skills = JsonSerializer.Deserialize<Dictionary<uint, BackendProjectileSkill>>("""
            {"8":{"key":"ordinary","speed":18000,"lifetime_ms":500,"cooldown_ms":1000,"damage":24},
             "27":{"key":"charged","requires_grant":true,"speed":24000,"lifetime_ms":6000,"cooldown_ms":8000,"damage":55,
             "hold":{"move_percent":65,"tiers":[{"hold_ms":1000,"cooldown_ms":8000,"power_percent":150}]}}}
            """, new JsonSerializerOptions { PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower })!;
        Require(skills[8].LifetimeTicks(61) == 31 && skills[27].LifetimeTicks(61) == 366 && skills[27].RequiresGrant &&
            skills[27].Hold?.Tiers[0].HoldMs == 1000 && skills[27].CooldownTicks(61) == 488 && skills[27].Damage == 55 &&
            ProjectileTrajectories.TryLinearStep(skills[8].Speed, 60, new(1, 0), out step) && step == new Position(300, 0),
            "Configured ranged skill values did not control the local preview at the room's tick rate.");

        var snapshot = new Astra.Network.Wire.Snapshot { Tick = 121 };
        snapshot.Actors.Add(new Astra.Network.Wire.Actor { Id = 17 });
        snapshot.Actors.Add(new Astra.Network.Wire.Actor
        {
            Id = 18,
            Data = new Astra.Network.Gameplay.View { RangedDamageBonus = 7,
                ProjectileSkills = { new Astra.Network.Gameplay.ProjectileSkillView { Action = 27, Damage = 42 } },
                Charges = { new Astra.Network.Gameplay.ChargeView { Action = 27, StartedTick = 90, NextTierTick = 150, MovePercent = 100 } } }.ToByteString(),
        });
        snapshot.Actors.Add(new Astra.Network.Wire.Actor
        {
            Id = 19,
            Data = new Astra.Network.Gameplay.View
            {
                ProjectileSkills = { new Astra.Network.Gameplay.ProjectileSkillView { Action = 27, ReadyTick = 175, Damage = 19 } },
            }.ToByteString(),
        });
        var actors = SnapshotFrame.FromWire(snapshot).Actors;
        Require(actors[0].ProjectileSkills.IsEmpty && actors[0].RangedDamageBonus == 0 &&
            actors[1].TryGetProjectileSkill(27, out var winding) && winding == new ProjectileSkillState(27, 0, 42) &&
            actors[1].TryGetCharge(27, out var hold) && hold == new HeldChargeState(27, 90, 0, 150, 100) &&
            actors[1].RangedDamageBonus == 7 &&
            actors[2].TryGetProjectileSkill(27, out var recovering) && recovering == new ProjectileSkillState(27, 175, 19),
            "The actor baseline lost template capability, ranged damage, current charge time, or cooldown for a resumed client.");

        var cooldown = new ProjectileCooldown();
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
        const uint firstGuard = 1u << 31;
        var nearbyBlocked = target with { Id = firstGuard, Position = new(550, 0), Space = attacker.Space };
        var furtherClear = nearbyBlocked with { Id = firstGuard + 1, Position = new(650, 100) };
        bool ClearPath(Position from, Position to) => CombatPreview.TerrainFraction(from, to, wall) == 1;
        Require(CombatPreview.SelectMeleeTarget(attacker, default, [nearbyBlocked, furtherClear], firstGuard, ClearPath)?.Id == furtherClear.Id &&
            CombatPreview.SelectMeleeTarget(attacker, default, [nearbyBlocked, furtherClear with { Health = 0 }], firstGuard, ClearPath)?.Id == nearbyBlocked.Id,
            "Automatic melee selection must prefer the reachable guard while allowing a swing at the only visible one.");
        ActorState[] guards = [target with { Health = 50, Position = new(550, 0), Space = 0, Id = 1u << 31 }];
        Require(!CombatPreview.TryProjectileImpact(default, new(1_000, 0), guards, 1u << 31, 0.2, 24, out _) &&
            CombatPreview.TryProjectileImpact(default, new(1_000, 0), guards, 1u << 31, 1, 24, out var bowImpact) &&
            bowImpact.Impact == new HitPreview(24, false) && bowImpact.Fraction == 0.37 &&
            CombatPreview.TryProjectileImpact(default, new(1_000, 0), guards, 1u << 31, 1, skills[27].Damage, out bowImpact) &&
            bowImpact.Impact == new HitPreview(55, true),
            "An arrow preview crossed terrain or used the wrong skill damage to estimate a lethal hit.");

        var path = new byte[25];
        BinaryPrimitives.WriteUInt64LittleEndian(path, 7);
        BinaryPrimitives.WriteInt32LittleEndian(path.AsSpan(8), -3);
        BinaryPrimitives.WriteInt32LittleEndian(path.AsSpan(16), 45);
        path[24] = (byte)ProjectileStop.Blocked;
        var visual = new WorldNotice(122, 0, 40, 0, 0, 0, path);
        Require(visual.TryReadProjectileTrace(out var trace) && trace ==
            new ProjectileTrace(7, new Position(-3, 0), new Position(45, 0), ProjectileStop.Blocked),
            "The projected effect did not stop at the authority's contact.");
        Require(!visual.TryReadProjectileResult(out _), "An observer effect was treated as a private result.");

        var response = new byte[13];
        BinaryPrimitives.WriteUInt64LittleEndian(response, 7);
        BinaryPrimitives.WriteUInt32LittleEndian(response.AsSpan(8), 1u << 31);
        response[12] = (byte)ProjectileStop.Hit;
        var privateNotice = new WorldNotice(122, 1, 41, 0, 0, 0, response);
        Require(privateNotice.TryReadProjectileResult(out var outcome) &&
            outcome == new ProjectileResult(7, 1u << 31, ProjectileStop.Hit), "The owner lost its hit result.");
        response[12] = (byte)ProjectileStop.Expired;
        Require(!privateNotice.TryReadProjectileResult(out _), "An expired projectile cannot contain a hit target.");
        var command = new PredictionOrigin(17, PredictionStream.Action, 13, 0);
        var canceled = new WorldNotice(123, 0, 42, 17, 0, 0, new byte[] { 27, 0, 0, 0 }) { Origin = command };
        Require(canceled.TryReadChargeCancellation(out var matched, out var action) && matched == command && action == 27 &&
            !(canceled with { Unreliable = true }).TryReadChargeCancellation(out _, out _) &&
            !(canceled with { Origin = null }).TryReadChargeCancellation(out _, out _) &&
            !(canceled with { Payload = new byte[1] }).TryReadChargeCancellation(out _, out _),
            "A cancellation lost its originating charge or accepted a malformed notice.");
        Console.WriteLine("Expedition projectile anchors and scoped effects passed.");
    }

    private static void Require(bool condition, string message)
    {
        if (!condition)
            throw new InvalidOperationException(message);
    }
}
