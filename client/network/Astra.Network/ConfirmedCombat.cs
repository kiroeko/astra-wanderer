using System.Buffers.Binary;
using Astra.Network.Gameplay;
using Google.Protobuf;

namespace Astra.Network;

public readonly record struct ConfirmedHit(uint Source, uint Target, int Damage, AttackElement Element);

public static class ConfirmedCombat
{
    private const uint HitNotice = 2;
    private const uint SpatialProjectileImpact = 43;

    public static ConfirmedHit[] ReadConfirmedHits(this WorldNotice notice)
    {
        if (notice.Value <= 0)
            return [];
        if (notice.Kind == SpatialProjectileImpact)
        {
            var data = notice.Payload.Span;
            if (data.Length != 30 || data[28] != (byte)ProjectileStop.Hit || data[29] > (byte)AttackElement.Wind)
                return [];
            var source = BinaryPrimitives.ReadUInt32LittleEndian(data[20..]);
            var target = BinaryPrimitives.ReadUInt32LittleEndian(data[24..]);
            return source != 0 && target != 0 ? [new(source, target, notice.Value, (AttackElement)data[29])] : [];
        }
        if (notice.Kind != HitNotice || notice.Source == 0 || notice.Target == 0)
            return [];
        HitDetails details;
        try
        {
            details = HitDetails.Parser.ParseFrom(notice.Payload.Span);
        }
        catch (InvalidProtocolBufferException)
        {
            return [];
        }
        var hits = new ConfirmedHit[1 + details.AdditionalTargets.Count];
        hits[0] = new(notice.Source, notice.Target, notice.Value, details.Element);
        for (var i = 0; i < details.AdditionalTargets.Count; ++i)
        {
            var extra = details.AdditionalTargets[i];
            hits[i + 1] = new(notice.Source, extra.Actor, extra.Damage, details.Element);
        }
        return hits;
    }
}
