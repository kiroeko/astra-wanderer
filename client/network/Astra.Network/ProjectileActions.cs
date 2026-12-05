using System.Buffers.Binary;
using Astra.Network.Wire;

namespace Astra.Network;

public sealed record BackendProjectileSkill(string Key, bool RequiresGrant, uint Speed, uint LifetimeMs, uint CooldownMs,
    int Damage, BackendChargeRules? Hold = null, uint HeldFlightMs = 0)
{
    public ulong CooldownTicks(uint tickRate) => Ticks(CooldownMs, tickRate);
    public ulong LifetimeTicks(uint tickRate, bool held = false) => Ticks(held && HeldFlightMs != 0 ? HeldFlightMs : LifetimeMs, tickRate);

    private static ulong Ticks(uint milliseconds, uint tickRate) => ((ulong)milliseconds * tickRate + 999) / 1000;
}

public sealed record BackendChargeRules(uint MovePercent, BackendChargeTier[] Tiers);
public sealed record BackendChargeTier(uint HoldMs, uint CooldownMs, uint PowerPercent);

public enum ChargePhase : byte { Press = 1, Aim = 2, Release = 3 }

/// <summary>Tracks locally predicted cooldowns until the authority rules on each activation.</summary>
public sealed class ProjectileCooldown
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

public static class ProjectileActions
{
    internal const uint FirstAction = 8;
    internal const int MaximumSkills = 8;
    private const uint ChargeCanceledNotice = 42;

    /// <summary>Use an authored projectile skill with an integer world-space aim direction.</summary>
    public static bool TryQueueProjectile(this GameClient client, uint action, uint motionRevision, Position aim, out ulong sequence)
    {
        if (action < FirstAction)
        {
            sequence = 0;
            return false;
        }
        Span<byte> payload = stackalloc byte[12];
        BinaryPrimitives.WriteUInt32LittleEndian(payload, motionRevision);
        BinaryPrimitives.WriteInt32LittleEndian(payload[4..], aim.X);
        BinaryPrimitives.WriteInt32LittleEndian(payload[8..], aim.Z);
        return client.TryQueuePredictedAction(action, payload, out sequence);
    }

    public static bool TryReadChargeCancellation(this WorldNotice notice, out PredictionOrigin origin, out uint action)
    {
        origin = default;
        action = 0;
        if (notice.Kind != ChargeCanceledNotice || notice.Unreliable || notice.Payload.Length != 4 ||
            notice.Origin is not { Stream: PredictionStream.Action, ActorId: not 0, Sequence: not 0 } input)
            return false;
        action = BinaryPrimitives.ReadUInt32LittleEndian(notice.Payload.Span);
        origin = input;
        return action != 0;
    }

    public static bool TryQueueHeldProjectile(this GameClient client, uint action, uint motionRevision, Position aim, ChargePhase phase,
        out ulong sequence)
    {
        sequence = 0;
        if (action < FirstAction || !Enum.IsDefined(phase))
            return false;
        Span<byte> payload = stackalloc byte[13];
        BinaryPrimitives.WriteUInt32LittleEndian(payload, motionRevision);
        BinaryPrimitives.WriteInt32LittleEndian(payload[4..], aim.X);
        BinaryPrimitives.WriteInt32LittleEndian(payload[8..], aim.Z);
        payload[12] = (byte)phase;
        return client.TryQueuePredictedAction(action, payload, out sequence);
    }

    public static bool TryQueueHeldSpatialProjectile(this GameClient client, uint action, Position aim, ChargePhase phase,
        out ulong sequence)
    {
        sequence = 0;
        if (action < FirstAction || !Enum.IsDefined(phase))
            return false;
        Span<byte> payload = stackalloc byte[13];
        BinaryPrimitives.WriteInt32LittleEndian(payload, aim.X);
        BinaryPrimitives.WriteInt32LittleEndian(payload[4..], aim.Y);
        BinaryPrimitives.WriteInt32LittleEndian(payload[8..], aim.Z);
        payload[12] = (byte)phase;
        return client.TryQueuePredictedAction(action, payload, out sequence);
    }

    public static bool TryQueueHeldSpatialStrike(this GameClient client, uint action, byte direction, ChargePhase phase, out ulong sequence)
    {
        sequence = 0;
        return direction <= 3 && Enum.IsDefined(phase) &&
            client.TryQueuePredictedAction(action, [direction, (byte)phase], out sequence);
    }
}
