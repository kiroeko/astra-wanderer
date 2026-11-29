namespace Astra.Network;

public readonly record struct HitPreview(int Damage, bool Fatal);
public readonly record struct BowImpactPreview(uint Guard, Position GuardPosition, HitPreview Impact, double Fraction);

/// <summary>Local combat estimates for presentation. Actor states remain authoritative.</summary>
public static class CombatPreview
{
    public static bool TryMeleeImpact(ActorState attacker, Position from, ActorState target, Position to,
        out HitPreview impact)
    {
        impact = default;
        if (attacker.Health <= 0 || target.Health <= 0 || attacker.Space != target.Space ||
            attacker.AttackDamage <= 0 || attacker.AttackRange is 0 or > int.MaxValue)
            return false;
        var x = Math.Abs((long)to.X - from.X);
        var z = Math.Abs((long)to.Z - from.Z);
        var range = (long)attacker.AttackRange;
        if (x > range || z > range || x * x + z * z > range * range)
            return false;
        impact = new(attacker.AttackDamage, attacker.AttackDamage >= target.Health);
        return true;
    }

    public static double TerrainFraction(Position from, Position to, IReadOnlyList<BackendMapBlocker> blockers)
    {
        var first = 1.0;
        foreach (var blocker in blockers)
        {
            if (Intersect(from, to, blocker.Bounds.Min, blocker.Bounds.Max, first, out var enter))
                first = enter;
        }
        return first;
    }

    public static bool TryBowImpact(Position from, Position to, ReadOnlySpan<ActorState> actors, uint firstGuard,
        double terrainFraction, out BowImpactPreview impact) =>
        TryBowImpact(from, to, actors, firstGuard, terrainFraction, BackendRangedSkills.Defaults.Ordinary.Damage, out impact);

    public static bool TryBowImpact(Position from, Position to, ReadOnlySpan<ActorState> actors, uint firstGuard,
        double terrainFraction, int damage, out BowImpactPreview impact)
    {
        const int radius = 180; // The currently authored expedition longbow collider.
        impact = default;
        if (damage <= 0)
            return false;
        var distance = terrainFraction;
        foreach (var target in actors)
        {
            if (target.Id < firstGuard || target.Health <= 0 || target.Space != 0)
                continue;
            var point = target.Position;
            if (Intersect(from, to, new(point.X - radius, point.Z - radius), new(point.X + radius, point.Z + radius), distance,
                out var fraction) && (fraction < distance || impact.Guard != 0 && fraction == distance && target.Id < impact.Guard))
            {
                distance = fraction;
                impact = new(target.Id, point, new(damage, damage >= target.Health), fraction);
            }
        }
        return impact.Guard != 0;
    }

    private static bool Intersect(Position from, Position to, Position min, Position max, double limit, out double enter)
    {
        enter = 0;
        var leave = limit;
        return ClipAxis(from.X, to.X, min.X, max.X, ref enter, ref leave) &&
            ClipAxis(from.Z, to.Z, min.Z, max.Z, ref enter, ref leave);
    }

    private static bool ClipAxis(int from, int to, int min, int max, ref double enter, ref double leave)
    {
        var delta = (double)to - from;
        if (delta == 0)
            return min <= from && from <= max;
        var near = (min - (double)from) / delta;
        var far = (max - (double)from) / delta;
        enter = Math.Max(enter, Math.Min(near, far));
        leave = Math.Min(leave, Math.Max(near, far));
        return enter <= leave;
    }
}
