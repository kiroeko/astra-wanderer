using System.Buffers.Binary;
using Astra.Network.Wire;

namespace Astra.Network;

public sealed record BackendProjectileSkill(string Key, bool RequiresGrant, uint Speed, uint LifetimeMs, uint CooldownMs,
    uint ChargeMs, int Damage)
{
    public ulong ChargeTicks(uint tickRate) => Ticks(ChargeMs, tickRate);
    public ulong CooldownTicks(uint tickRate) => Ticks(CooldownMs, tickRate);
    public ulong LifetimeTicks(uint tickRate) => Ticks(LifetimeMs, tickRate);

    private static ulong Ticks(uint milliseconds, uint tickRate) => ((ulong)milliseconds * tickRate + 999) / 1000;
}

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

    public static bool TryReadProjectileCancellation(this WorldNotice notice, out PredictionOrigin origin)
    {
        origin = default;
        if (notice.Kind != ChargeCanceledNotice || notice.Unreliable || !notice.Payload.IsEmpty ||
            notice.Origin is not { Stream: PredictionStream.Action, ActorId: not 0, Sequence: not 0 } action)
            return false;
        origin = action;
        return true;
    }
}
