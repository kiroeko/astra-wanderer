using System.Reflection;
using Astra.Game;
using Astra.Network;
using Astra.Network.Wire;
using Godot;

// Compiled exclusively into the temporary Godot project used by the scene test.
public partial class GodotSeamProbe : Node
{
    private const uint Guard = 1U << 31;
    private static readonly FieldInfo ClientField = typeof(ArenaClient).GetField("_client", BindingFlags.NonPublic | BindingFlags.Instance)
        ?? throw new InvalidOperationException("The Godot seam probe must observe the scene's live GameClient.");
    private static readonly FieldInfo LocalLootPreview = typeof(ArenaGround).GetField("_lootPreviews", BindingFlags.NonPublic | BindingFlags.Instance)
        ?? throw new InvalidOperationException("The Godot seam probe must observe local-only loot markers.");
    private static readonly FieldInfo VisibleLoot = typeof(ArenaClient).GetField("_visibleLoot", BindingFlags.NonPublic | BindingFlags.Instance)
        ?? throw new InvalidOperationException("The Godot seam probe must observe visible loot.");
    private static readonly FieldInfo ClaimingLoot = typeof(ArenaClient).GetField("_claimingLoot", BindingFlags.NonPublic | BindingFlags.Instance)
        ?? throw new InvalidOperationException("The Godot seam probe must observe pickups awaiting a receipt.");
    private static readonly MethodInfo NearbyLoot = typeof(ArenaClient).GetMethod("NearbyLoot", BindingFlags.NonPublic | BindingFlags.Instance)
        ?? throw new InvalidOperationException("The Godot seam probe needs the loot selector.");
    private static readonly FieldInfo BowDisplayField = typeof(ArenaClient).GetField("_bowDisplay", BindingFlags.NonPublic | BindingFlags.Instance)
        ?? throw new InvalidOperationException("The Godot seam probe needs the arrow display.");
    private static readonly MethodInfo Conditions = typeof(GameClient).Assembly.GetType("Astra.Network.NativeTransport")!
        .GetMethod("SetTestConditions", BindingFlags.NonPublic | BindingFlags.Static)
        ?? throw new InvalidOperationException("The Godot seam probe needs the GNS test conditions.");
    private ArenaClient _scene = null!;
    private GameClient? _client;
    private bool _watching;
    private uint _actor, _peer, _revision, _peerRevision, _guardRevision;
    private ulong _epoch;
    private ulong _crossed;
    private int _receipts;
    private ulong _lastReceipt;
    private string _failure = "";

    public void Attach(ArenaClient scene)
    {
        _scene = scene;
        ProcessPriority = 100; // Read receipts after the scene's Update, before its next Update clears them.
    }

    public override void _Process(double delta)
    {
        var next = (GameClient?)ClientField.GetValue(_scene);
        if (!ReferenceEquals(next, _client))
        {
            if (_watching)
                _failure = "The game replaced its original room connection.";
            if (_client != null)
                _client.AuthorityUpdated -= OnAuthority;
            _client = next;
            if (_client != null)
                _client.AuthorityUpdated += OnAuthority;
        }

        if (!_watching || _client == null)
            return;
        if (_client.State != ClientState.Active)
            _failure = "The original connection stopped being active.";
        foreach (var receipt in _client.Results)
        {
            if (receipt.Code != ResultCode.Applied || receipt.Sequence != _lastReceipt + 1)
                _failure = $"Expected one ordered accepted action receipt, got {receipt}. " +
                    $"Latest={_client.LatestTick}, next={_client.NextActionTick}, meleeReady={Find(_actor)?.AttackReadyTick}.";
            _lastReceipt = receipt.Sequence;
            _receipts++;
        }
    }

    public bool CanWatch() => _client is { State: ClientState.Active, RecordsReady: true } &&
        _client.LatestActors.Length == 3 && Find(Guard) is { Health: > 0 };

    public bool Watch()
    {
        if (!CanWatch())
            return false;
        var client = _client!;
        _actor = client.ActorId;
        _epoch = client.Epoch;
        _revision = Find(_actor)!.Value.MotionRevision;
        _guardRevision = Find(Guard)!.Value.MotionRevision;
        foreach (var actor in client.LatestActors)
            if (actor.Id != _actor && actor.Id != Guard)
                (_peer, _peerRevision) = (actor.Id, actor.MotionRevision);
        _watching = true;
        return true;
    }

    public void StopWatchingSeam() => _watching = false;
    public bool HasCombatStats(int damage, int ranged) => _client is { State: ClientState.Active } client &&
        client.Epoch == _epoch && Find(client.ActorId) is { } actor &&
        actor.AttackDamage == damage && actor.RangedDamageBonus == ranged;

    public int X() => Find(_actor)?.Position.X ?? int.MinValue;
    public int GuardX() => Find(Guard)?.Position.X ?? int.MinValue;
    public int GuardHealth() => Find(Guard)?.Health ?? -1;
    public bool MeleeIsReady() => _client is { } client && Find(_actor) is { } actor &&
        client.LatestTick >= System.Math.Max(actor.AttackReadyTick, actor.AttackImpactTick);
    public bool ExpectsLethal() => Find(_actor) is { AttackDamage: > 0 } actor && Find(Guard) is { Health: > 0 } guard &&
        guard.Health <= actor.AttackDamage;
    public int PendingLootMarkers() => LocalLootPreview.GetValue(_scene.GetNode<ArenaGround>("Ground")) is Position[] points ? points.Length : -1;
    public bool PickingUpLoot() => ClaimingLoot.GetValue(_scene) is HashSet<string> { Count: > 0 };
    public bool PrefersReachableLoot()
    {
        if (_client?.MapCollision is not { } terrain || !_client.TryRenderLocal(out var actor))
            return false;
        var origin = actor.State.Position;
        var blocked = new Position(origin.X, 380);
        var reachable = new Position(origin.X - 650, origin.Z);
        if (!terrain.TryReadSegment(origin, blocked, out var blockers) || CombatPreview.TerrainFraction(origin, blocked, blockers) >= 1)
            return false;
        var original = VisibleLoot.GetValue(_scene);
        try
        {
            var item = new BackendItem("seam-mark", 1);
            VisibleLoot.SetValue(_scene, new[] { new BackendLoot("behind-wall", blocked, item), new BackendLoot("reachable", reachable, item) });
            return NearbyLoot.Invoke(_scene, [origin]) is BackendLoot { Id: "reachable" };
        }
        finally { VisibleLoot.SetValue(_scene, original); }
    }

    public bool HasPredictedArrow() => ReadBowDisplay("_previews") is System.Collections.IDictionary previews && previews.Count > 0;
    public bool HasPredictedCharge() => ReadBowDisplay("_charge") is not null;
    public bool CanUseChargedBow() => Find(_actor) is { } actor &&
        actor.TryGetProjectileSkill(ArenaClient.ChargedBowAction, out _);
    public bool CanUseProjectile(uint action) => Find(_actor) is { } actor && actor.TryGetProjectileSkill(action, out _);
    public bool SeesProjectile(uint action)
    {
        if (_client is null)
            return false;
        foreach (var (key, data) in _client.Records)
            if (ProjectileTrajectories.TryReadTrajectory(key, data.Span, out var trajectory) && trajectory.Action == action)
                return true;
        return false;
    }
    public int AuthoritativeArrows() => ReadBowDisplay("_flights") is System.Collections.IDictionary flights ? flights.Count : -1;
    public void SetSendLag(uint milliseconds) => Conditions.Invoke(null, [milliseconds, 0u, 0u]);

    private object? ReadBowDisplay(string field)
    {
        var display = BowDisplayField.GetValue(_scene)!;
        return display.GetType().GetField(field, BindingFlags.NonPublic | BindingFlags.Instance)!.GetValue(display);
    }
    public int Receipts() => _receipts;
    public int Pending() => _client?.PendingActions ?? 0;
    public long Crossed() => checked((long)_crossed);
    public string Epoch() => _epoch.ToString();
    public string Failure() => _failure;
    public bool SeesOnly(string key) => _client?.ReadVisiblePortals() is [{ Key: var value }] && value == key;

    private void OnAuthority(AuthorityUpdate update)
    {
        if (!_watching || update.Stream != AuthorityStream.Snapshot)
            return;
        var self = Find(_actor);
        if (update.Baseline || _client!.Epoch != _epoch || _client.ActorId != _actor ||
            self is not { Space: 0, Health: > 0 } || self.Value.MotionRevision != _revision ||
            Find(_peer) is not { Space: 0, Health: > 0 } peer || peer.MotionRevision != _peerRevision ||
            Find(Guard) is not { Space: 0 } guard || guard.MotionRevision != _guardRevision)
            _failure = $"The original visible actors or room epoch changed at tick {update.Tick}.";
        if (self is { Position.X: >= 8000 } && _crossed == 0)
            _crossed = update.Tick;
        if (_crossed != 0 && self is { Position.X: < 8000 })
            _failure = $"The player unexpectedly returned west at tick {update.Tick}.";
    }

    private ActorState? Find(uint id)
    {
        if (_client == null)
            return null;
        foreach (var actor in _client.LatestActors)
            if (actor.Id == id)
                return actor;
        return null;
    }
}
