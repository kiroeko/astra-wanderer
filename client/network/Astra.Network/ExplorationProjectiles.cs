using System.Buffers.Binary;
using System.Globalization;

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

public static class ExplorationProjectiles
{
    public const uint BowAction = 8;
    public const string Collection = "expedition-projectiles";
    private const uint EffectNotice = 40;
    private const uint ResultNotice = 41;
    private const int BowSpeed = 24_000;

    /// <summary>Queue a longbow command using an integer world-space aim direction.</summary>
    public static bool TryQueueExpeditionBow(this GameClient client, uint motionRevision, Position aim, out ulong sequence)
    {
        Span<byte> payload = stackalloc byte[12];
        BinaryPrimitives.WriteUInt32LittleEndian(payload, motionRevision);
        BinaryPrimitives.WriteInt32LittleEndian(payload[4..], aim.X);
        BinaryPrimitives.WriteInt32LittleEndian(payload[8..], aim.Z);
        return client.TryQueuePredictedAction(BowAction, payload, out sequence);
    }

    /// <summary>The current expedition longbow's integer step for a provisional local flight.</summary>
    public static bool TryPreviewBowStep(uint tickRate, Position aim, out Position step)
    {
        step = default;
        if (tickRate == 0 || aim == default || Math.Abs((long)aim.X) > 2_000_000 || Math.Abs((long)aim.Z) > 2_000_000)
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
        var speed = BowSpeed / tickRate;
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

    private static Position ReadPoint(ReadOnlySpan<byte> data) =>
        new(BinaryPrimitives.ReadInt32LittleEndian(data), BinaryPrimitives.ReadInt32LittleEndian(data[4..]));
}
