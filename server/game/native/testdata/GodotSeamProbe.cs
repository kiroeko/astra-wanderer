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
                _failure = $"Expected one ordered accepted melee receipt, got {receipt}.";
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

    public int X() => Find(_actor)?.Position.X ?? int.MinValue;
    public int GuardHealth() => Find(Guard)?.Health ?? -1;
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
