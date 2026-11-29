using System.Buffers.Binary;
using System.Globalization;
using Astra.Network.Wire;

namespace Astra.Network;

public enum ProjectileStop : byte { Flying, Blocked, Hit, Expired }

public readonly record struct ExpeditionProjectile(
    ulong Id, ulong AnchorTick, ulong ExpiresAtTick, Position Position, Position Step, uint Owner, ulong ShotSequence)
{
    public bool MatchesLocalShot(uint actor, ulong sequence) => sequence != 0 && Owner == actor && ShotSequence == sequence;

    public (double X, double Z) SampleAt(double tick)
    {
        var elapsed = Math.Clamp(tick - AnchorTick, 0, ExpiresAtTick - AnchorTick);
        return (Position.X + Step.X * elapsed, Position.Z + Step.Z * elapsed);
    }
}

/// <summary>One locally visible sweep, including a terminal impact if it stopped.</summary>
public readonly record struct ExpeditionProjectileTrace(ulong Id, Position From, Position To, ProjectileStop Stop);

/// <summary>The private authoritative outcome sent to the firing seat.</summary>
public readonly record struct ExpeditionProjectileResult(ulong Id, uint Target, ProjectileStop Stop);

public sealed record BackendRangedSkill(uint Speed, uint LifetimeMs, uint CooldownMs, uint ChargeMs, int Damage)
{
    public ulong ChargeTicks(uint tickRate) => Ticks(ChargeMs, tickRate);
    public ulong CooldownTicks(uint tickRate) => Ticks(CooldownMs, tickRate);
    public ulong LifetimeTicks(uint tickRate) => Ticks(LifetimeMs, tickRate);

    private static ulong Ticks(uint milliseconds, uint tickRate) => ((ulong)milliseconds * tickRate + 999) / 1000;
}

public sealed record BackendRangedSkills(BackendRangedSkill Ordinary, BackendRangedSkill Charged)
{
    public static BackendRangedSkills Defaults { get; } = new(new(24_000, 500, 1_000, 0, 24), new(24_000, 6_000, 8_000, 1_000, 55));
}

/// <summary>Track locally predicted ordinary bow cooldowns until the authority rules on each shot.</summary>
public sealed class ExpeditionBowCooldown
{
    private readonly Dictionary<ulong, ulong> _pending = [];
    private ulong _confirmedReadyTick;
    public ulong ReadyTick { get; private set; }

    public void Start(ulong sequence, ulong issuedTick, ulong cooldownTicks)
    {
        var ready = issuedTick + cooldownTicks;
        _pending.Add(sequence, ready);
        ReadyTick = Math.Max(ReadyTick, ready);
    }

    public void Resolve(ActionReceipt receipt, ulong cooldownTicks)
    {
        if (!_pending.Remove(receipt.Sequence, out var predictedReadyTick))
            return;
        if (receipt.Code == ResultCode.Applied)
            _confirmedReadyTick = Math.Max(_confirmedReadyTick, receipt.Tick + cooldownTicks);
        else if (receipt.Code == ResultCode.AlreadyProcessed)
            _confirmedReadyTick = Math.Max(_confirmedReadyTick, predictedReadyTick);
        ReadyTick = _confirmedReadyTick;
        foreach (var ready in _pending.Values)
            ReadyTick = Math.Max(ReadyTick, ready);
    }

    public void ClearPending()
    {
        _pending.Clear();
        ReadyTick = _confirmedReadyTick;
    }

    public void Reset()
    {
        _confirmedReadyTick = 0;
        ClearPending();
    }
}

public static class ExplorationProjectiles
{
    public const uint BowAction = 8;
    public const uint ChargedBowAction = 9;
    public const string Collection = "expedition-projectiles";
    private const uint EffectNotice = 40;
    private const uint ResultNotice = 41;
    private const uint ChargeCanceledNotice = 42;
    /// <summary>Queue a bow shot using an integer world-space aim direction.</summary>
    public static bool TryQueueExpeditionBow(this GameClient client, uint motionRevision, Position aim, out ulong sequence) =>
        QueueShot(client, BowAction, motionRevision, aim, out sequence);

    /// <summary>Start charging the long-range shot, if the authority allows this character to use it.</summary>
    public static bool TryQueueExpeditionChargedBow(this GameClient client, uint motionRevision, Position aim, out ulong sequence) =>
        QueueShot(client, ChargedBowAction, motionRevision, aim, out sequence);

    private static bool QueueShot(GameClient client, uint action, uint motionRevision, Position aim, out ulong sequence)
    {
        Span<byte> payload = stackalloc byte[12];
        BinaryPrimitives.WriteUInt32LittleEndian(payload, motionRevision);
        BinaryPrimitives.WriteInt32LittleEndian(payload[4..], aim.X);
        BinaryPrimitives.WriteInt32LittleEndian(payload[8..], aim.Z);
        return client.TryQueuePredictedAction(action, payload, out sequence);
    }

    public static bool TryPreviewBowStep(uint tickRate, Position aim, out Position step) =>
        TryPreviewBowStep(BackendRangedSkills.Defaults.Ordinary, tickRate, aim, out step);

    /// <summary>Compute the skill's integer step for a provisional local flight.</summary>
    public static bool TryPreviewBowStep(BackendRangedSkill skill, uint tickRate, Position aim, out Position step)
    {
        step = default;
        if (tickRate == 0 || skill.Speed > int.MaxValue || aim == default ||
            Math.Abs((long)aim.X) > 2_000_000 || Math.Abs((long)aim.Z) > 2_000_000)
            return false;
        const long scale = 1 << 10;
        var x = (long)aim.X;
        var z = (long)aim.Z;
        var squared = (x * x + z * z) * (scale * scale);
        var length = (long)Math.Sqrt(squared);
        // Correct any rounding on the square root before taking the integer velocity.
        if (length * length > squared)
            length--;
        if ((length + 1) * (length + 1) <= squared)
            length++;
        var speed = skill.Speed / tickRate;
        step = new((int)(x * speed * scale / length), (int)(z * speed * scale / length));
        return step != default;
    }

    /// <summary>Read a current anchor from an already committed regional record.</summary>
    public static bool TryReadProjectile(RoomRecordKey key, ReadOnlySpan<byte> data, out ExpeditionProjectile projectile)
    {
        projectile = default;
        if (key.Collection != Collection || data.Length != 44 ||
            !ulong.TryParse(key.Id, NumberStyles.None, CultureInfo.InvariantCulture, out var id) || id == 0)
            return false;

        var anchorTick = BinaryPrimitives.ReadUInt64LittleEndian(data);
        var expiresAt = BinaryPrimitives.ReadUInt64LittleEndian(data[8..]);
        var step = ReadPoint(data[24..]);
        var owner = BinaryPrimitives.ReadUInt32LittleEndian(data[32..]);
        if (anchorTick >= expiresAt || step == default || owner == 0)
            return false;

        projectile = new(id, anchorTick, expiresAt, ReadPoint(data[16..]), step, owner,
            BinaryPrimitives.ReadUInt64LittleEndian(data[36..]));
        return true;
    }

    public static bool TryReadProjectileTrace(this WorldNotice notice, out ExpeditionProjectileTrace trace)
    {
        trace = default;
        var data = notice.Payload.Span;
        if (notice.Kind != EffectNotice || data.Length != 25 || data[24] > (byte)ProjectileStop.Expired)
            return false;
        var id = BinaryPrimitives.ReadUInt64LittleEndian(data);
        if (id == 0)
            return false;
        trace = new(id, ReadPoint(data[8..]), ReadPoint(data[16..]), (ProjectileStop)data[24]);
        return true;
    }

    public static bool TryReadProjectileResult(this WorldNotice notice, out ExpeditionProjectileResult result)
    {
        result = default;
        var data = notice.Payload.Span;
        if (notice.Kind != ResultNotice || data.Length != 13 || data[12] is 0 or > (byte)ProjectileStop.Expired)
            return false;
        var id = BinaryPrimitives.ReadUInt64LittleEndian(data);
        var stop = (ProjectileStop)data[12];
        var target = BinaryPrimitives.ReadUInt32LittleEndian(data[8..]);
        if (id == 0 || (stop == ProjectileStop.Hit) != (target != 0))
            return false;
        result = new(id, target, stop);
        return true;
    }

    public static bool TryReadChargeCancellation(this WorldNotice notice, out PredictionOrigin origin)
    {
        origin = default;
        if (notice.Kind != ChargeCanceledNotice || notice.Unreliable || !notice.Payload.IsEmpty ||
            notice.Origin is not { Stream: PredictionStream.Action, ActorId: not 0, Sequence: not 0 } action)
            return false;
        origin = action;
        return true;
    }

    private static Position ReadPoint(ReadOnlySpan<byte> data) =>
        new(BinaryPrimitives.ReadInt32LittleEndian(data), BinaryPrimitives.ReadInt32LittleEndian(data[4..]));
}
