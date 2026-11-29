using System.Buffers.Binary;
using System.Globalization;

namespace Astra.Network;

public enum ProjectileStop : byte { Flying, Blocked, Hit, Expired }

/// <summary>A segment of a projectile trajectory on the authoritative room clock.</summary>
public readonly record struct ProjectileTrajectory(
    ulong Id, ulong AnchorTick, ulong ExpiresAtTick, Position Position, Position Step, uint Owner, ulong ActionSequence,
    uint Action)
{
    public bool MatchesAction(uint actor, ulong sequence) => sequence != 0 && Owner == actor && ActionSequence == sequence;

    public (double X, double Z) SampleAt(double tick)
    {
        var elapsed = Math.Clamp(tick - AnchorTick, 0, ExpiresAtTick - AnchorTick);
        return (Position.X + Step.X * elapsed, Position.Z + Step.Z * elapsed);
    }
}

public readonly record struct ProjectileSample(double X, double Z, Position Step);
public readonly record struct ProjectileTrace(ulong Id, Position From, Position To, ProjectileStop Stop);
public readonly record struct ProjectileResult(ulong Id, uint Target, ProjectileStop Stop);

/// <summary>Samples visible trajectory changes in order on a forward-moving presentation clock.</summary>
public sealed class ProjectileTrack(ProjectileTrajectory first, ulong observedAtTick)
{
    private ProjectileTrajectory _current = first;
    private ulong _latestAnchor = first.AnchorTick;
    private Queue<ProjectileTrajectory>? _future;

    public uint Owner => _current.Owner;

    public bool MatchesAction(uint actor, ulong sequence) => _current.MatchesAction(actor, sequence);

    public void Update(ProjectileTrajectory next)
    {
        if (next.Id != _current.Id || next.Owner != _current.Owner || next.ActionSequence != _current.ActionSequence ||
            next.Action != _current.Action ||
            next.AnchorTick <= _latestAnchor)
            return;
        _latestAnchor = next.AnchorTick;
        (_future ??= new()).Enqueue(next);
    }

    public bool TrySampleAt(double tick, out ProjectileSample sample)
    {
        // A late observer receives the same trajectory as the original observers.
        // Start at the state that admitted this flight to their current view.
        tick = Math.Max(tick, observedAtTick);
        while (_future is { } future && future.TryPeek(out var next) && next.AnchorTick <= tick)
            _current = future.Dequeue();

        sample = default;
        if (tick < _current.AnchorTick || tick >= _current.ExpiresAtTick)
            return false;
        var (x, z) = _current.SampleAt(tick);
        sample = new(x, z, _current.Step);
        return true;
    }
}

public static class ProjectileTrajectories
{
    public const string Collection = "projectiles";
    private const uint EffectNotice = 40;
    private const uint ResultNotice = 41;

    /// <summary>Compute the integer step for a provisional linear projectile.</summary>
    public static bool TryLinearStep(uint speed, uint tickRate, Position aim, out Position step)
    {
        step = default;
        if (tickRate == 0 || speed > int.MaxValue || aim == default ||
            Math.Abs((long)aim.X) > 2_000_000 || Math.Abs((long)aim.Z) > 2_000_000)
            return false;
        const long scale = 1 << 10;
        var x = (long)aim.X;
        var z = (long)aim.Z;
        var squared = (x * x + z * z) * (scale * scale);
        var length = (long)Math.Sqrt(squared);
        // Correct rounding on the square root before taking the integer velocity.
        if (length * length > squared)
            length--;
        if ((length + 1) * (length + 1) <= squared)
            length++;
        var units = speed / tickRate;
        step = new((int)(x * units * scale / length), (int)(z * units * scale / length));
        return step != default;
    }

    /// <summary>Read a motion segment from a committed regional record.</summary>
    public static bool TryReadTrajectory(RoomRecordKey key, ReadOnlySpan<byte> data, out ProjectileTrajectory projectile)
    {
        projectile = default;
        if (key.Collection != Collection || data.Length != 48 ||
            !ulong.TryParse(key.Id, NumberStyles.None, CultureInfo.InvariantCulture, out var id) || id == 0)
            return false;

        var anchorTick = BinaryPrimitives.ReadUInt64LittleEndian(data);
        var expiresAt = BinaryPrimitives.ReadUInt64LittleEndian(data[8..]);
        var step = ReadPoint(data[24..]);
        var owner = BinaryPrimitives.ReadUInt32LittleEndian(data[32..]);
        var action = BinaryPrimitives.ReadUInt32LittleEndian(data[44..]);
        if (anchorTick >= expiresAt || step == default || owner == 0 || action < ProjectileActions.FirstAction)
            return false;

        projectile = new(id, anchorTick, expiresAt, ReadPoint(data[16..]), step, owner,
            BinaryPrimitives.ReadUInt64LittleEndian(data[36..]), action);
        return true;
    }

    public static bool TryReadProjectileTrace(this WorldNotice notice, out ProjectileTrace trace)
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

    public static bool TryReadProjectileResult(this WorldNotice notice, out ProjectileResult result)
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
