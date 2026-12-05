using Astra.Network.Wire;

namespace Astra.Network;

public readonly record struct MoveDirection(int X, int Z)
{
    internal MoveDirection Normalized => new(Math.Sign(X), Math.Sign(Z));
}

public readonly record struct Position(int X, int Z)
{
    public int Y { get; init; }
}

/// <summary>A submitted pose and the accepted pose in the snapshot that acknowledged it.</summary>
public readonly record struct PoseCorrection(Position Proposed, Position Accepted, ulong MoveSequence, ulong SnapshotTick);

/// <summary>A mode-defined public status. A zero expiry lasts until the authority removes it.</summary>
public readonly record struct ActorStatus(uint Id, ulong ExpiresAtTick)
{
    public bool IsActiveAt(ulong tick) => ExpiresAtTick == 0 || tick < ExpiresAtTick;
}

/// <summary>A projectile skill available to the actor, with its authoritative activation and cooldown timing.</summary>
public readonly record struct ProjectileSkillState(uint Action, ulong ReadyTick, int Damage);
public readonly record struct HeldChargeState(uint Action, ulong StartedTick, uint Tier, ulong NextTierTick, uint MovePercent);

public readonly record struct ActorState(
    uint Id,
    Position Position,
    uint Space,
    uint MotionRevision,
    int MoveUnitsPerTick,
    int Health,
    int MaxHealth,
    uint HitRadius,
    ulong AttackImpactTick,
    ulong AttackReadyTick)
{
    public ReadOnlyMemory<ActorStatus> Statuses { get; init; }
    public int AttackDamage { get; init; }
    public uint AttackRange { get; init; }
    public uint AttackWindupTicks { get; init; }
    public int RangedDamageBonus { get; init; }
    public ReadOnlyMemory<ProjectileSkillState> ProjectileSkills { get; init; }
    public ReadOnlyMemory<HeldChargeState> Charges { get; init; }
    public string? CharacterId { get; init; }
    public string? CharacterTemplate { get; init; }
    public bool Withdrawing { get; init; }
    public bool AwaitingFormationSwitch { get; init; }
    public uint GuardDropQuantity { get; init; }
    /// <summary>The input responsible for this actor, when the room supplies a prediction origin.</summary>
    public PredictionOrigin? Origin { get; init; }

    public bool TryGetStatus(uint id, out ActorStatus status)
    {
        foreach (var item in Statuses.Span)
        {
            if (item.Id == id)
            {
                status = item;
                return true;
            }
        }
        status = default;
        return false;
    }

    public bool TryGetProjectileSkill(uint action, out ProjectileSkillState skill)
    {
        foreach (var state in ProjectileSkills.Span)
        {
            if (state.Action == action)
            {
                skill = state;
                return true;
            }
        }
        skill = default;
        return false;
    }

    public bool TryGetCharge(uint action, out HeldChargeState charge)
    {
        foreach (var state in Charges.Span)
        {
            if (state.Action == action)
            {
                charge = state;
                return true;
            }
        }
        charge = default;
        return false;
    }

    internal bool ContinuousWith(ActorState other) =>
        Space == other.Space && MotionRevision == other.MotionRevision && Origin == other.Origin;
}

public readonly record struct RenderActor(ActorState State, double X, double Z)
{
    public double Y { get; init; } = State.Position.Y;
}
public readonly record struct ActionReceipt(ulong Sequence, ulong Tick, ResultCode Code)
{
    /// <summary>Optional mode-defined data returned to the requesting seat.</summary>
    public ReadOnlyMemory<byte> Payload { get; init; }
}
/// <summary>An effect identified by its authoritative source tick and original zero-based frame index.</summary>
public readonly record struct WorldNotice(
    ulong Tick, int Index, uint Kind, uint Source, uint Target, int Value, ReadOnlyMemory<byte> Payload)
{
    /// <summary>Whether this effect was delivered without reliable transport or retry.</summary>
    public bool Unreliable { get; init; }
    /// <summary>The input responsible for this effect, when the room supplies a prediction origin.</summary>
    public PredictionOrigin? Origin { get; init; }
}
public readonly record struct RoomRecordKey(string Collection, string Id);
/// <summary>The newest presentation value for a live field. AnchorTick identifies its reliable creation or replacement.</summary>
public readonly record struct ProjectedRoomRecord(ulong AnchorTick, ulong Tick, ReadOnlyMemory<byte> Data);
public enum PredictionStatus { Pending, Confirmed, Rejected, Uncertain }
public readonly record struct ActionPrediction(ulong Sequence, uint Kind, PredictionStatus Status);
public readonly record struct PredictionStep(ulong Tick, MoveDirection Movement);
public enum AuthorityStream { Snapshot, Records }
public readonly record struct AuthorityUpdate(ulong Tick, AuthorityStream Stream, bool Baseline)
{
    /// <summary>Last fixed-step input consumed when this particular state was produced.</summary>
    public ulong ConsumedInputSequence { get; init; }
}

public enum ClientState
{
    Idle,
    Connecting,
    Joining,
    Active,
    Disconnected,
    Failed,
    Reconnecting,
}

public sealed record ClientOptions
{
    public bool AllowDirectIp { get; init; }
    public string? ExpectedUdpHost { get; init; }
    /// <summary>Chunk source and cache owned by this room client for exploration movement prediction.</summary>
    public MapCollisionStream? MapCollision { get; init; }
    public TimeSpan JoinTimeout { get; init; } = TimeSpan.FromSeconds(8);
    public TimeSpan PingInterval { get; init; } = TimeSpan.FromSeconds(1);
    public TimeSpan ProbeTimeout { get; init; } = TimeSpan.FromSeconds(4);
    public TimeSpan RoomIdleTimeout { get; init; } = TimeSpan.FromSeconds(8);
    /// <summary>Set a recovery policy to resume established room connections after transient loss.</summary>
    public ReconnectPolicy? Reconnect { get; init; }
    public TimeSpan InterpolationDelay { get; init; } = TimeSpan.FromMilliseconds(100);
    public bool AdaptInterpolationToJitter { get; init; } = true;
    public TimeSpan MaxAdaptiveInterpolationDelay { get; init; } = TimeSpan.FromMilliseconds(100);
    public TimeSpan CorrectionHalfLife { get; init; } = TimeSpan.FromMilliseconds(70);
    public double SnapDistance { get; init; } = 1_000;
    public uint PredictionLeadTicks { get; init; } = 1;
    public uint ExtrapolationTicks { get; init; } = 2;
    public int PredictionHistoryTicks { get; init; } = 256;
    public int SnapshotHistorySize { get; init; } = 64;
    public int MaxPacketsPerUpdate { get; init; } = 256;

    internal void Validate()
    {
        if (ExpectedUdpHost is { } host && (AllowDirectIp || host.Contains('\0') || !host.StartsWith("astra-h-", StringComparison.Ordinal)) ||
            JoinTimeout <= TimeSpan.Zero ||
            PingInterval < TimeSpan.FromMilliseconds(250) || PingInterval > TimeSpan.FromSeconds(10) ||
            ProbeTimeout < TimeSpan.FromMilliseconds(250) || ProbeTimeout > TimeSpan.FromSeconds(30) ||
            RoomIdleTimeout < TimeSpan.Zero || RoomIdleTimeout > TimeSpan.FromMinutes(2) ||
            InterpolationDelay < TimeSpan.Zero || InterpolationDelay > TimeSpan.FromSeconds(2) ||
            MaxAdaptiveInterpolationDelay < TimeSpan.Zero || MaxAdaptiveInterpolationDelay > TimeSpan.FromSeconds(1) ||
            CorrectionHalfLife <= TimeSpan.Zero || CorrectionHalfLife > TimeSpan.FromSeconds(2) ||
            !double.IsFinite(SnapDistance) || SnapDistance <= 0 ||
            PredictionLeadTicks > 120 || ExtrapolationTicks > 30 ||
            PredictionHistoryTicks is < 8 or > 2048 || SnapshotHistorySize is < 2 or > 256 ||
            MaxPacketsPerUpdate is < 1 or > 4096)
        {
            throw new ArgumentOutOfRangeException(nameof(ClientOptions));
        }
        Reconnect?.Validate();
    }
}

internal sealed class SnapshotFrame(ulong tick, ActorState[] actors)
{
    internal ulong Tick { get; } = tick;
    internal ActorState[] Actors { get; } = actors;

    internal bool TryActor(uint id, out ActorState actor)
    {
        var lo = 0;
        var hi = Actors.Length;
        while (lo < hi)
        {
            var mid = (lo + hi) / 2;
            if (Actors[mid].Id < id)
                lo = mid + 1;
            else
                hi = mid;
        }
        if (lo < Actors.Length && Actors[lo].Id == id)
        {
            actor = Actors[lo];
            return true;
        }
        actor = default;
        return false;
    }

    internal static SnapshotFrame FromWire(Snapshot snapshot)
    {
        if (snapshot.Tick >= (1UL << 52) || snapshot.Actors.Count > 256)
            throw new InvalidDataException("Invalid snapshot bounds.");
        var actors = new ActorState[snapshot.Actors.Count];
        uint previous = 0;
        HashSet<PredictionOrigin>? origins = null;
        for (var i = 0; i < actors.Length; i++)
        {
            var actor = snapshot.Actors[i];
            if (actor.Id <= previous || actor.MoveUnitsPerTick < 0)
                throw new InvalidDataException("Invalid snapshot actor.");
            previous = actor.Id;
            var fighter = Gameplay.View.Parser.ParseFrom(actor.Data);
            var origin = PredictionOrigin.Read(actor.PredictionOrigin);
            if (origin is { } source && !(origins ??= []).Add(source))
                throw new InvalidDataException("Duplicate snapshot prediction origin.");
            actors[i] = new ActorState(actor.Id, new Position(actor.X, actor.Z) { Y = actor.Y }, actor.Space, actor.MotionRevision,
                actor.MoveUnitsPerTick, fighter.Health, fighter.MaxHealth, fighter.HitRadius,
                fighter.AttackImpactTick, fighter.AttackReadyTick)
            {
                Statuses = ReadStatuses(actor, snapshot.Tick), Origin = origin, AttackDamage = fighter.AttackDamage,
                AttackRange = fighter.AttackRange, AttackWindupTicks = fighter.AttackWindupTicks,
                RangedDamageBonus = fighter.RangedDamageBonus,
                ProjectileSkills = ReadProjectileSkills(fighter),
                Charges = ReadCharges(fighter, snapshot.Tick),
                CharacterId = fighter.CharacterId.Length == 0 ? null : fighter.CharacterId,
                CharacterTemplate = fighter.CharacterTemplate.Length == 0 ? null : fighter.CharacterTemplate,
                Withdrawing = fighter.Withdrawing,
                AwaitingFormationSwitch = fighter.AwaitingFormationSwitch,
                GuardDropQuantity = fighter.GuardDropQuantity,
            };
        }
        return new SnapshotFrame(snapshot.Tick, actors);
    }

    private static ReadOnlyMemory<ProjectileSkillState> ReadProjectileSkills(Gameplay.View view)
    {
        if (view.ProjectileSkills.Count == 0)
            return default;
        if (view.ProjectileSkills.Count > ProjectileActions.MaximumSkills)
            throw new InvalidDataException("Too many projectile skills in the actor state.");
        var skills = new ProjectileSkillState[view.ProjectileSkills.Count];
        var previous = ProjectileActions.FirstAction - 1;
        for (var index = 0; index < skills.Length; index++)
        {
            var skill = view.ProjectileSkills[index];
            if (skill.Action <= previous || skill.ReadyTick >= (1UL << 52) ||
                skill.Damage is < 1 or > 1_000_000)
                throw new InvalidDataException("Invalid or unordered projectile skill state.");
            previous = skill.Action;
            skills[index] = new(skill.Action, skill.ReadyTick, skill.Damage);
        }
        return skills;
    }

    private static ReadOnlyMemory<HeldChargeState> ReadCharges(Gameplay.View view, ulong tick)
    {
        if (view.Charges.Count == 0)
            return default;
        var charges = new HeldChargeState[view.Charges.Count];
        uint previous = 0;
        for (var index = 0; index < charges.Length; index++)
        {
            var hold = view.Charges[index];
            if (hold.Action <= previous || hold.StartedTick == 0 || hold.StartedTick > tick || hold.Tier > 8 ||
                hold.NextTierTick != 0 && hold.NextTierTick <= tick || hold.MovePercent is 0 or > 100)
                throw new InvalidDataException("Invalid or unordered charge state.");
            previous = hold.Action;
            charges[index] = new(hold.Action, hold.StartedTick, hold.Tier, hold.NextTierTick, hold.MovePercent);
        }
        return charges;
    }

    private static ReadOnlyMemory<ActorStatus> ReadStatuses(Actor actor, ulong tick)
    {
        if (actor.Statuses.Count == 0)
            return default;
        var statuses = new ActorStatus[actor.Statuses.Count];
        uint previous = 0;
        for (var i = 0; i < statuses.Length; i++)
        {
            var status = actor.Statuses[i];
            if (status.Id <= previous || (status.ExpiresAtTick != 0 && status.ExpiresAtTick <= tick))
                throw new InvalidDataException("Invalid snapshot actor status.");
            previous = status.Id;
            statuses[i] = new ActorStatus(status.Id, status.ExpiresAtTick);
        }
        return statuses;
    }
}
