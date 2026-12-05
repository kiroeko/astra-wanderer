using System.Diagnostics;
using System.Runtime.InteropServices;
using Astra.Network.Wire;
using Google.Protobuf;

namespace Astra.Network;

/// <summary>Drive the client from the Godot main thread or another serial game loop.</summary>
public sealed partial class GameClient : IDisposable
{
    public const uint ProtocolVersion = 1;
    private const int MaxPayloadBytes = 512;
    private const int MaxResponseBytes = 512;
    private readonly ClientOptions _options;
    private readonly MovementPredictor _movement;
    private RemoteTimeline _remote;
    private readonly HeartbeatProbes _probes;
    private readonly SnapshotTiming _snapshotTiming;
    private readonly SnapshotAssembler _snapshots = new();
    private readonly StepInputQueue _stepInputs = new();
    private readonly List<PendingAction> _pending = [];
    private readonly List<ActionReceipt> _results = [];
    private readonly Queue<(ulong Sequence, Position Pose)> _sentPoses = new();
    private PoseCorrection? _poseCorrection;
    private readonly RoomEventStream _events = new();
    private readonly RoomRecordReplica _records = new();
    private readonly Stopwatch _time = Stopwatch.StartNew();
    private ApplicationTraffic _closedTraffic;
    private NativeTransport? _transport;
    private ServerClock? _clock;
    private SnapshotFrame? _latest;
    private ByteString _token = ByteString.Empty;
    private string _address = "";
    private string _room = "";
    private byte[]? _joinPacket;
    private byte[]? _welcomeAck;
    private double _joinDeadline;
    private ulong _epoch;
    private ulong _baselineTick;
    private byte[]? _sceneReadyPacket;
    private bool _sceneReadyQueued;
    private uint _rate;
    private uint _moveInterval;
    private uint _predictionLead;
    private uint _maxPending;
    private ulong _moveSequence;
    private ulong _actionSequence;
    private ulong _nextMoveTick;
    private ulong _pingId;
    private double _nextPing;
    private double _lastUpdate;
    private double _lastRoomActivity;
    private bool _resumeInvalidated;
    private bool _disposed;

    /// <param name="options">Room client options.</param>
    /// <param name="movement">Optional deterministic movement step.</param>
    /// <param name="prepareReconnect">Optional asynchronous preparation before an automatic attempt. Honor cancellation before changing transport credentials.</param>
    /// <param name="resolveReconnect">Resolve a clustered seat through its authenticated control plane. A null target means authority is still moving.</param>
    public GameClient(ClientOptions? options = null, Func<ActorState, MoveDirection, Position>? movement = null,
        Func<CancellationToken, Task>? prepareReconnect = null,
        Func<CancellationToken, Task<RoomReconnectTarget?>>? resolveReconnect = null)
    {
        _options = options ?? new ClientOptions();
        _options.Validate();
        _outputs = new PredictionOutputs(_options.PredictionHistoryTicks);
        _hasPendingPredictionInput = HasPendingPredictionInput;
        _prepareReconnect = prepareReconnect;
        _resolveReconnect = resolveReconnect;
        if (resolveReconnect is not null && _options.Reconnect is null)
            throw new ArgumentException("Resolving a room authority requires a reconnect policy.", nameof(options));
        _movement = new MovementPredictor(_options, movement ?? (_options.MapCollision is { } collision
            ? collision.Move
            : NativeTransport.StepMove));
        _remote = new RemoteTimeline(_options.SnapshotHistorySize, _options.ExtrapolationTicks);
        _probes = new HeartbeatProbes(_options.ProbeTimeout);
        _snapshotTiming = new SnapshotTiming(_options);
    }

    public ClientState State { get; private set; }
    public FailureCode? ServerFailure { get; private set; }
    /// <summary>The registered gameplay reason for a denied join, when supplied.</summary>
    public string? ServerFailureReason { get; private set; }
    public int TransportReason { get; private set; }
    public bool AuthorityClosedLink => ReconnectSchedule.IsApplicationClose(TransportReason);
    public string? Error { get; private set; }
    public uint ActorId { get; private set; }
    private uint _seatId;
    public MapCollisionStream? MapCollision => _options.MapCollision;
    public uint TickRate => _rate;
    public ulong Epoch => _epoch;
    public ulong LatestTick => _latest?.Tick ?? 0;
    public ulong PredictedTick => _movement.Tick;
    /// <summary>The simulation tick that a newly queued action will carry.</summary>
    public ulong NextActionTick => Math.Max(LatestTick, _movement.Tick) + 1;
    public ulong LastMoveAcknowledged { get; private set; }
    public ulong LastInputAcknowledged => _stepInputs.Acknowledged;
    public int InputQueueSize => _stepInputs.Capacity;
    /// <summary>Ordered samples after the last consumed input. Read before the next queue mutation or Update.</summary>
    public ReadOnlySpan<StepInputSample> PendingStepInputs => _stepInputs.Pending;
    public double RemoteRenderTick => _remote.RenderTick;
    public double RoundTripMilliseconds => 1_000 * (_clock?.RttSeconds ?? 0);
    public double JitterMilliseconds => 1_000 * (_clock?.JitterSeconds ?? 0);
    public double SnapshotJitterMilliseconds => 1_000 * _snapshotTiming.JitterSeconds;
    public double EffectiveInterpolationMilliseconds => 1_000 * _snapshotTiming.DelaySeconds;
    public ProbeStatistics Probes => _probes.Statistics;
    /// <summary>A snapshot of application traffic over this client's lifetime, including across connection changes.</summary>
    /// <remarks>Read from the same serial loop as <see cref="Update"/>. A new client starts with zero counters.</remarks>
    public ApplicationTraffic ApplicationTraffic => _transport is { } transport
        ? _closedTraffic.Add(transport.ApplicationTraffic) : _closedTraffic;
    public TimeSpan? LastPongAge => _probes.LastReceived is { } received
        ? TimeSpan.FromSeconds(_time.Elapsed.TotalSeconds - received) : null;
    public bool RoomTimedOut { get; private set; }
    public ulong Corrections => _movement.CorrectionCount;
    public ulong ReplayedTicks => _movement.ReplayedTicks;
    public int PendingActions => _pending.Count;
    public ReadOnlySpan<ActorState> LatestActors => _latest?.Actors;
    // Results and events belong to the most recent Update.
    public ReadOnlySpan<ActionReceipt> Results => CollectionsMarshal.AsSpan(_results);
    /// <summary>Effects released during the latest Update. Record dependencies can delay an earlier effect past a newer one.</summary>
    public ReadOnlySpan<WorldNotice> Events => _events.Delivered;
    public IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>> Records => _records.Records;
    /// <summary>True once this connection has received its full authoritative record baseline.</summary>
    public bool RecordsReady => _records.Ready;

    /// <summary>Confirms the application's entry scene is loaded for the current connection.</summary>
    public bool TryReportSceneReady()
    {
        if (State != ClientState.Active || !RecordsReady)
            return false;
        if (!_sceneReadyQueued)
        {
            if (MapCollision is { } collision && (!TryAuthoritativeActor(ActorId, out var actor) ||
                !collision.TryReadSegment(actor.Position, actor.Position, out _)))
                return false;
            _sceneReadyPacket = new Packet { SceneReady = new SceneReady { Epoch = _epoch, BaselineTick = _baselineTick } }.ToByteArray();
            _sceneReadyQueued = true;
        }
        return true;
    }
    public ulong RecordsTick => _records.Tick;
    public ulong RecordsInputAcknowledged => _records.InputAcknowledged;
    /// <summary>Read a live field's latest presentation sample or its reliable initial value.</summary>
    public bool TryGetProjectedRecord(RoomRecordKey key, out ProjectedRoomRecord record) => _records.TryGetProjection(key, out record);
    public event System.Action<ActionPrediction>? PredictionChanged;
    /// <summary>Reports each new predicted tick during Update.</summary>
    public event System.Action<PredictionStep>? PredictionStepped;
    /// <summary>Reports an applied baseline, snapshot or record patch during Update.</summary>
    public event System.Action<AuthorityUpdate>? AuthorityUpdated;
    /// <summary>Reports the source tick of a packet that updated at least one presentation field during Update.</summary>
    public event System.Action<ulong>? RecordProjectionUpdated;
    internal StateContracts ActiveStateContracts { get; private set; } = new();
    internal event System.Action<StateContracts>? CheckingStateContracts;
    internal event System.Action<bool, IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>>, IReadOnlyCollection<RoomRecordKey>> CommittedRecords
    {
        add => _records.Committed += value;
        remove => _records.Committed -= value;
    }
    internal event System.Action ResettingRecords
    {
        add => _records.Resetting += value;
        remove => _records.Resetting -= value;
    }

    /// <summary>Bind the Windows DLL by path before the first connection.</summary>
    public static void LoadNativeLibrary(string path) => NativeTransport.LoadLibrary(path);

    /// <summary>Drop the process's UDP trust and identity when no socket is active.</summary>
    public static void ResetUdpCredentials() => NativeTransport.ResetUdpCredentials();

    public byte[] CopyResumeToken() => _token.ToByteArray();
    /// <summary>Whether this client has a resume token and has received no definitive seat failure.</summary>
    public bool CanResume => !_disposed && !_token.IsEmpty && !_resumeInvalidated &&
        (ServerFailure is null or FailureCode.Overloaded) && !ReconnectSchedule.IsApplicationClose(TransportReason);

    /// <summary>Start a fresh join or restore a saved seat with its resume token.</summary>
    public void Connect(string address, string room, ReadOnlySpan<byte> ticket,
        ReadOnlySpan<byte> resumeToken = default, string authorityGeneration = "")
    {
        ObjectDisposedException.ThrowIf(_disposed, this);
        if (string.IsNullOrEmpty(address) || address.Contains('\0') || string.IsNullOrEmpty(room) ||
            room.Length > 64 || ticket.Length > 2048 ||
            !resumeToken.IsEmpty && (resumeToken.Length != 32 || !ticket.IsEmpty) ||
            _resolveReconnect is not null && !ValidAuthorityGeneration(authorityGeneration))
            throw new ArgumentException("Invalid address, room or credentials.");
        _address = address;
        _room = room;
        _token = ByteString.CopyFrom(resumeToken);
        _resumeInvalidated = false;
        _epoch = _actionSequence = 0;
        ActorId = 0;
        _seatId = 0;
        _latest = null;
        Disconnect();
        AbandonPredictions();
        _authorityGeneration = authorityGeneration;
        _expectedUdpHost = _options.ExpectedUdpHost;
        if (_resolveReconnect is not null)
            _stepInputs.RetainForRecovery();
        StartConnection(ByteString.CopyFrom(ticket));
    }

    /// <summary>Resume this instance's seat and retry unresolved actions with their original sequences.</summary>
    public void Reconnect()
    {
        ObjectDisposedException.ThrowIf(_disposed, this);
        if (_token.IsEmpty)
            throw new InvalidOperationException("The server has not issued a resume token.");
        if (!CanResume)
            throw new InvalidOperationException("The previous room seat cannot be resumed.");
        if (_resolveReconnect is not null)
        {
            Disconnect();
            BeginReconnect(_time.Elapsed.TotalSeconds);
            return;
        }
        Disconnect();
        StartConnection(ByteString.Empty);
    }

    private void StartConnection(ByteString ticket, double? deadline = null)
    {
        _clock = null;
        _rate = 0;
        _probes.Reset();
        _snapshotTiming.Reset(1, 0, _time.Elapsed.TotalSeconds);
        RoomTimedOut = false;
        _joinPacket = new Packet
        {
            Join = new Join { Version = ProtocolVersion, Room = _room, Ticket = ticket, ResumeToken = _token },
        }.ToByteArray();
        ServerFailure = null;
        ServerFailureReason = null;
        Error = null;
        TransportReason = 0;
        _transport = NativeTransport.Connect(_reconnectTarget?.Address ?? _address, _options.AllowDirectIp,
            _reconnectTarget?.ExpectedUdpHost ?? _expectedUdpHost);
        _joinDeadline = deadline ?? _time.Elapsed.TotalSeconds + _options.JoinTimeout.TotalSeconds;
        State = ClientState.Connecting;
    }

    public void Disconnect()
    {
        StopReconnect();
        ReconnectAttempts = 0;
        CloseTransport();
    }

    private void CloseTransport()
    {
        if (_transport is { } transport)
        {
            transport.Dispose();
            _closedTraffic = _closedTraffic.Add(transport.ApplicationTraffic);
        }
        _transport = null;
        _reconnectTarget = null;
        _joinPacket = null;
        _welcomeAck = null;
        _snapshots.Reset();
        _records.Reset();
        MapCollision?.ApplyDoorRecords(null);
        _events.Reset();
        _outputs.ClearPresentation();
        ActiveStateContracts = new();
        State = ClientState.Disconnected;
    }

    public void Dispose()
    {
        Disconnect();
        _disposed = true;
        MapCollision?.Dispose();
        AbandonPredictions();
    }

    public bool TryQueueAction(uint kind, ReadOnlySpan<byte> payload, out ulong sequence) =>
        TryQueueAction(kind, payload, predicted: false, reply: null, out sequence);

    public uint SeatActorId => _seatId;

    public bool TrySwitchCharacter(int slot, out ulong sequence)
    {
        sequence = 0;
        if (slot is < 1 or > 3 || ActorId == 0 || ActorId == SeatActorId)
            return false;
        return TryQueueAction(7, [(byte)(slot - 1)], out sequence);
    }

    /// <summary>Queue a room action and wait independently for its authoritative receipt.</summary>
    /// <remarks>Keep driving Update. Timeout or cancellation ends the wait; the queued action can still execute.</remarks>
    public Task<ActionReceipt> RequestAsync(uint kind, ReadOnlyMemory<byte> payload, TimeSpan timeout,
        CancellationToken cancellationToken = default)
    {
        cancellationToken.ThrowIfCancellationRequested();
        if (timeout <= TimeSpan.Zero || timeout.TotalMilliseconds > uint.MaxValue - 1)
            throw new ArgumentOutOfRangeException(nameof(timeout));
        var reply = new TaskCompletionSource<ActionReceipt>(TaskCreationOptions.RunContinuationsAsynchronously);
        if (!TryQueueAction(kind, payload.Span, predicted: false, reply, out _))
            throw new InvalidOperationException("Unable to queue the room request.");
        return reply.Task.WaitAsync(timeout, cancellationToken);
    }

    /// <summary>Queue one mode-defined fixed-step sample. A full window returns false without allocating a sequence.</summary>
    public bool TryQueueStepInput(ulong clientTick, ReadOnlySpan<byte> payload, out ulong sequence)
    {
        sequence = 0;
        return State == ClientState.Active && _stepInputs.TryQueue(clientTick, payload, out sequence);
    }

    /// <summary>Start a local effect and reconcile it with the authoritative action receipt.</summary>
    /// <remarks>When a remote target is supplied, stamp a view containing the current attacker and target.</remarks>
    public bool TryQueuePredictedAction(uint kind, ReadOnlySpan<byte> payload, out ulong sequence, uint targetActorId = 0) =>
        TryQueueAction(kind, payload, predicted: true, reply: null, out sequence, targetActorId);

    private bool TryQueueAction(uint kind, ReadOnlySpan<byte> payload, bool predicted, TaskCompletionSource<ActionReceipt>? reply,
        out ulong sequence, uint targetActorId = 0)
    {
        sequence = 0;
        if (State != ClientState.Active || kind == 0 || payload.Length > MaxPayloadBytes ||
            _pending.Count >= _maxPending || _actionSequence == ulong.MaxValue)
            return false;
        sequence = ++_actionSequence;
        var action = new Wire.Action
        {
            Epoch = _epoch,
            Sequence = sequence,
            Kind = kind,
            IssuedTick = NextActionTick,
            Payload = ByteString.CopyFrom(payload),
            View = _latest is { } latest ? _remote.CaptureView(latest, ActorId, targetActorId) : _remote.CaptureView(),
            ControlledActorId = ActorId == SeatActorId ? 0 : ActorId,
        };
        var pending = new PendingAction(sequence, kind, action.IssuedTick, new Packet { Action = action }.ToByteArray(), predicted, reply);
        RecordActionForRecovery(pending);
        _pending.Add(pending);
        TraceAction(ActionTraceStage.Queued, pending, LatestTick);
        ReportPrediction(pending, PredictionStatus.Pending);
        return true;
    }

    public bool TryRenderLocal(out RenderActor actor)
    {
        actor = State == ClientState.Active ? _movement.Render : default;
        return State == ClientState.Active;
    }

    public bool TryRenderRemote(uint actorId, out RenderActor actor)
    {
        actor = default;
        return State == ClientState.Active && actorId != ActorId && _remote.TrySample(actorId, out actor);
    }

    public bool TryAuthoritativeActor(uint id, out ActorState actor)
    {
        actor = default;
        return State == ClientState.Active && _latest is { } latest && latest.TryActor(id, out actor);
    }

    /// <summary>Submit a pose resolved by the local scene. The room authorizes or rejects it.</summary>
    public void UpdatePose(Position pose) => UpdateCore(default, pose);

    public bool TryTakePoseCorrection(out PoseCorrection correction)
    {
        correction = _poseCorrection.GetValueOrDefault();
        if (_poseCorrection is null)
            return false;
        _poseCorrection = null;
        return true;
    }

    public void Update(MoveDirection direction = default) => UpdateCore(direction, null);

    private void UpdateCore(MoveDirection direction, Position? pose)
    {
        ObjectDisposedException.ThrowIf(_disposed, this);
        _results.Clear();
        _events.ClearDelivered();
        _outputs.ClearPresentation();
        var now = _time.Elapsed.TotalSeconds;
        var delta = now - _lastUpdate;
        _lastUpdate = now;
        if (_reconnect is { } recovery && UpdateReconnect(recovery, now))
            return;
        var transport = _transport;
        if (transport is null)
            return;
        try
        {
            if (State == ClientState.Active)
                _movement.Decay(delta);
            var collision = MapCollision;
            var before = collision is null ? default : ActorId == 0 ? collision.Map.Camp : _movement.Render.State.Position;
            collision?.Update(before, now);
            NativeTransport.Pump();
            ReadPackets(transport, now);
            if (!ReferenceEquals(_transport, transport))
                return;
            if (State == ClientState.Joining && _joinPacket is not null && transport.Send(_joinPacket, reliable: true))
                _joinPacket = null;
            if (State == ClientState.Active)
            {
                if (collision is not null && _movement.Render.State.Position != before)
                    collision.Update(_movement.Render.State.Position, now);
                _probes.Expire(now);
                if (_options.RoomIdleTimeout != TimeSpan.Zero && now - _lastRoomActivity >= _options.RoomIdleTimeout.TotalSeconds)
                {
                    RoomTimedOut = true;
                    ConnectionLost("No authoritative room traffic within the application timeout.", now, retryable: true);
                }
                else
                    UpdateActive(transport, direction.Normalized, pose, now, delta);
            }
            else if ((State == ClientState.Connecting || State == ClientState.Joining) && now >= _joinDeadline)
                Fail("Join timed out.");
        }
        catch (InvalidProtocolBufferException)
        {
            Fail("Malformed Astra network packet.", invalidateResume: true);
        }
        catch (InvalidDataException exception)
        {
            Fail(exception.Message, invalidateResume: true);
        }
        catch (IOException exception)
        {
            ConnectionLost(exception.Message, now, retryable: false);
        }
    }

    private void ReadPackets(NativeTransport transport, double now)
    {
        for (var i = 0; i < _options.MaxPacketsPerUpdate && transport.Read(out var item, out var payload); i++)
        {
            switch (item.Kind)
            {
                case 1:
                    State = ClientState.Joining;
                    break;
                case 2:
                    TransportReason = item.Reason;
                    ConnectionLost($"UDP connection closed ({TransportReason}).", now, ReconnectSchedule.IsTransportTimeout(item.Reason));
                    return;
                case 3:
                    Receive(Packet.Parser.ParseFrom(payload), now, item.MessageIsUnreliable, payload.Length);
                    if (!ReferenceEquals(_transport, transport))
                        return;
                    break;
            }
        }
    }

    private void Receive(Packet packet, double now, bool unreliable, int packetBytes)
    {
        if (packet.Failure is { } failure)
        {
            ServerFailure = failure.Code;
            ServerFailureReason = failure.Code == FailureCode.JoinRejected && ValidFailureReason(failure.Reason) ? failure.Reason : null;
            var message = failure.Code switch
            {
                FailureCode.Kicked => "The room ended this seat.",
                FailureCode.VisitOwnerOffline => "The world owner is offline.",
                FailureCode.SessionReplaced => "The game session moved to another device.",
                _ => $"Server refused the connection ({failure.Code}).",
            };
            if (failure.Code == FailureCode.RoomAuthorityLost || IsReconnecting && failure.Code == FailureCode.Overloaded)
                ConnectionLost(message, now, retryable: true);
            else
                Fail(message);
            return;
        }
        if (State == ClientState.Joining && packet.Welcome is { } welcome)
        {
            AcceptWelcome(welcome, now);
            return;
        }
        if (State != ClientState.Active)
            return;

        if (packet.Snapshot is { } snapshot && snapshot.Epoch == _epoch && snapshot.Tick > _baselineTick)
        {
            if (!unreliable || packetBytes > SnapshotAssembler.MaxDatagramBytes)
                throw new InvalidDataException("Invalid unfragmented snapshot envelope.");
            ApplySnapshot(snapshot, now);
        }
        if (packet.SnapshotPart is { } part && _snapshots.Apply(part, unreliable, packetBytes) is { } complete)
            ApplySnapshot(complete, now);
        if (packet.Pong is { } pong && pong.Epoch == _epoch && pong.ServerTick >= _baselineTick && pong.ServerTick < (1UL << 52) &&
            _probes.Acknowledge(pong.Nonce, now, out var sent))
        {
            _clock!.Pong(pong.ServerTick, sent, now);
            _lastRoomActivity = now;
        }
        if (packet.Result is { } result && result.Epoch == _epoch && ReceiveResult(result))
            _lastRoomActivity = now;
        if (packet.Records is { } records && records.Epoch == _epoch)
        {
            if (_records.Apply(records) is { } update)
            {
                MapCollision?.ApplyDoorRecords(_records.Records);
                AuthorityUpdated?.Invoke(update);
                var delivered = _events.Delivered.Length;
                _events.Release(_records);
                PresentEffectsAfter(delivered);
            }
            _lastRoomActivity = now;
        }
        if (packet.RecordProjection is { } projection && projection.Epoch == _epoch)
        {
            if (!unreliable)
                throw new InvalidDataException("Record projections require unreliable delivery.");
            if (_records.ApplyProjection(projection))
            {
                _lastRoomActivity = now;
                RecordProjectionUpdated?.Invoke(projection.Tick);
            }
        }
        if (packet.Events is { } events && events.Epoch == _epoch)
        {
            var delivered = _events.Delivered.Length;
            if (_events.Receive(events, _records, unreliable))
            {
                _lastRoomActivity = now;
                PresentEffectsAfter(delivered);
            }
        }
    }

    private static bool ValidFailureReason(string reason)
    {
        if (reason.Length is < 1 or > 48 || reason[0] is < 'a' or > 'z')
            return false;
        foreach (var character in reason)
            if (character is not (>= 'a' and <= 'z' or >= '0' and <= '9' or '_'))
                return false;
        return true;
    }

    private void ApplySnapshot(Snapshot snapshot, double now)
    {
        var frame = SnapshotFrame.FromWire(snapshot);
        _snapshots.ObserveComplete(frame.Tick);
        _remote.Insert(frame);
        if (frame.Tick <= LatestTick)
            return;
        var actorId = snapshot.ControlledActorId == 0 ? _seatId : snapshot.ControlledActorId;
        if (!frame.TryActor(actorId, out var local))
            throw new InvalidDataException("Local actor missing from snapshot.");
        var changedActor = ActorId != actorId;
        ActorId = actorId;
        _latest = frame;
        _lastRoomActivity = now;
        LastMoveAcknowledged = snapshot.LastMoveSequence;
        while (_sentPoses.TryPeek(out var proposed) && proposed.Sequence <= LastMoveAcknowledged)
        {
            _sentPoses.Dequeue();
            if (proposed.Sequence == LastMoveAcknowledged && proposed.Pose != local.Position)
                _poseCorrection = new(proposed.Pose, local.Position, proposed.Sequence, frame.Tick);
        }
        _stepInputs.Confirm(snapshot.LastInputSequence);
        _clock!.Observe(frame.Tick, now);
        _snapshotTiming.Observe(frame.Tick, now);
        if (changedActor)
        {
            _sentPoses.Clear();
            _poseCorrection = null;
            _movement.Reset(frame.Tick, local);
        }
        else
            _movement.Reconcile(frame.Tick, local);
        _outputs.ObserveActors(frame.Actors, frame.Tick);
        PublishOutputChanges();
        if (State != ClientState.Active || _latest != frame)
            return;
        AuthorityUpdated?.Invoke(new(frame.Tick, AuthorityStream.Snapshot, false) { ConsumedInputSequence = snapshot.LastInputSequence });
    }

    private void AcceptWelcome(Welcome welcome, double now)
    {
        var baseline = welcome.Baseline;
        if (!welcome.HasMaxViewExtrapolationTicks || welcome.Version != ProtocolVersion || welcome.Room != _room || welcome.ResumeToken.Length != 32 ||
            baseline is null || baseline.Epoch == 0 || _epoch != 0 && _epoch != baseline.Epoch ||
            welcome.TicksPerSecond is 0 or > 240 ||
            welcome.MoveIntervalTicks == 0 || welcome.MoveIntervalTicks > welcome.TicksPerSecond ||
            welcome.SnapshotIntervalTicks == 0 || welcome.SnapshotIntervalTicks > welcome.TicksPerSecond ||
            welcome.MaxPendingActions is 0 or > 127 || welcome.MaxActionLeadTicks > welcome.TicksPerSecond * 2 ||
            welcome.InputQueueSize > 128)
            throw new InvalidDataException("Invalid Astra welcome.");
        var frame = SnapshotFrame.FromWire(baseline);
        var actorId = baseline.ControlledActorId == 0 ? welcome.ActorId : baseline.ControlledActorId;
        if (!frame.TryActor(actorId, out var local) || _seatId != 0 && _seatId != welcome.ActorId ||
            !_token.IsEmpty && !_token.Equals(welcome.ResumeToken))
            throw new InvalidDataException("Invalid local seat.");

        var moved = _reconnectTarget is { } target && target.AuthorityGeneration != _authorityGeneration;
        if (moved)
        {
            if (LatestTick > frame.Tick && LatestTick - frame.Tick > welcome.TicksPerSecond * 20UL)
                throw new InvalidDataException("The restored authority exceeds the retained time window.");
            _stepInputs.ResumeFromCheckpoint((int)welcome.InputQueueSize, baseline.LastInputSequence);
            ReplayActions(welcome.LastActionSequence, welcome.MaxActionLeadTicks);
        }
        else
        {
            _stepInputs.Resume((int)welcome.InputQueueSize, baseline.LastInputSequence);
        }

        var contracts = welcome.StateContracts;
        if (contracts == null || contracts.CalculateSize() > 8 * 1024 ||
            contracts.Collections.Any(c => !c.GraphFingerprint.IsEmpty &&
                (c.GraphFingerprint.Length != 32 || c.Fields.Count != 0 || c.UnreliableFields.Count != 0)) ||
            contracts.Collections.Select(c => c.Collection).Distinct(StringComparer.Ordinal).Count() != contracts.Collections.Count)
            throw new InvalidDataException("Invalid room state contracts.");
        CheckingStateContracts?.Invoke(contracts);
        ActiveStateContracts = contracts;
        _records.BeginBaseline(welcome);
        MapCollision?.ApplyDoorRecords(_records.Records);
        _latest = frame;
        _token = welcome.ResumeToken;
        _seatId = welcome.ActorId;
        ActorId = actorId;
        _epoch = baseline.Epoch;
        _baselineTick = frame.Tick;
        _sceneReadyPacket = null;
        _sceneReadyQueued = false;
        _welcomeAck = welcome.StateLaneRequiresAck
            ? new Packet { WelcomeAck = new WelcomeAck { Epoch = _epoch, BaselineTick = _baselineTick } }.ToByteArray()
            : null;
        _snapshots.Reset(_epoch, frame.Tick);
        _events.Reset(frame.Tick);
        _rate = welcome.TicksPerSecond;
        _moveInterval = welcome.MoveIntervalTicks;
        _predictionLead = Math.Min(_options.PredictionLeadTicks, welcome.MaxActionLeadTicks);
        _maxPending = welcome.MaxPendingActions;
        _moveSequence = LastMoveAcknowledged = baseline.LastMoveSequence;
        _sentPoses.Clear();
        _poseCorrection = null;
        _actionSequence = Math.Max(_actionSequence, welcome.LastActionSequence);
        _nextMoveTick = frame.Tick;
        _nextPing = now;
        _lastRoomActivity = now;
        _clock = new ServerClock(_rate, welcome.SnapshotIntervalTicks, frame.Tick, now);
        _snapshotTiming.Reset(_rate, frame.Tick, now);
        _movement.Reset(frame.Tick, local);
        var maxLead = Math.Min(_options.ExtrapolationTicks, welcome.MaxViewExtrapolationTicks);
        _remote = new RemoteTimeline(_options.SnapshotHistorySize, maxLead);
        _remote.Reset(frame);
        foreach (var pending in _pending)
            pending.Sent = false;
        if (_reconnectTarget is { } resolved)
        {
            _authorityGeneration = resolved.AuthorityGeneration;
            _address = resolved.Address;
            _expectedUdpHost = resolved.ExpectedUdpHost;
        }
        StopReconnect();
        State = ClientState.Active;
        _outputs.Begin(_epoch, _seatId);
        _outputs.ObserveActors(frame.Actors, frame.Tick);
        PublishOutputChanges();
        if (State != ClientState.Active || _latest != frame)
            return;
        AuthorityUpdated?.Invoke(new(frame.Tick, AuthorityStream.Snapshot, true) { ConsumedInputSequence = baseline.LastInputSequence });
        if (RecordsReady)
            AuthorityUpdated?.Invoke(new(frame.Tick, AuthorityStream.Records, true) { ConsumedInputSequence = baseline.LastInputSequence });
    }

    private bool ReceiveResult(ActionResult result)
    {
        var index = _pending.FindIndex(p => p.Sequence == result.Sequence);
        if (index < 0)
            return false;
        if (result.Code is not (ResultCode.Applied or ResultCode.Rejected or ResultCode.Expired or ResultCode.AlreadyProcessed))
            throw new InvalidDataException($"Server rejected action sequence {result.Sequence}.");
        if (result.Payload.Length > MaxResponseBytes ||
            !result.Payload.IsEmpty && result.Code is not (ResultCode.Applied or ResultCode.Rejected))
            throw new InvalidDataException("Invalid room action response payload.");
        var receipt = new ActionReceipt(result.Sequence, result.Tick, result.Code) { Payload = result.Payload.Memory };
        var pending = _pending[index];
        _pending.RemoveAt(index);
        // A replay of an action already completed on the previous authority
        // repairs the simulation. The original caller was already notified.
        if (pending.Historical)
            return true;
        TraceAction(ActionTraceStage.Receipt, pending, receipt.Tick, receipt.Code);
        _results.Add(receipt);
        pending.Reply?.TrySetResult(receipt);
        _outputs.ObserveReceipt(result.Sequence, result.Code);
        ReportPrediction(pending, result.Code switch
        {
            ResultCode.Applied => PredictionStatus.Confirmed,
            ResultCode.AlreadyProcessed => PredictionStatus.Uncertain,
            _ => PredictionStatus.Rejected,
        });
        PublishOutputChanges();
        return true;
    }

    private void UpdateActive(NativeTransport transport, MoveDirection direction, Position? pose, double now, double delta)
    {
        if (_welcomeAck is { } ack)
        {
            if (!transport.Send(ack, reliable: true))
                return;
            _welcomeAck = null;
        }
        if (_sceneReadyPacket is { } ready && transport.Send(ready, reliable: true))
            _sceneReadyPacket = null;
        var clock = _clock!;
        var estimate = clock.Estimate(now);
        var targetTick = (ulong)Math.Floor(estimate) + _predictionLead;
        for (var i = 0; i < 8 && _movement.Tick < targetTick; i++)
        {
            _movement.Step(direction);
            PredictionStepped?.Invoke(new(_movement.Tick, direction));
        }
        _snapshotTiming.Advance(delta, clock.JitterSeconds);
        _remote.Advance(estimate - _snapshotTiming.DelaySeconds * _rate);
        _stepInputs.Flush(transport, _epoch);

        var outstanding = 0U;
        foreach (var pending in _pending)
        {
            if (outstanding++ >= _maxPending)
                break;
            if (!pending.Sent)
            {
                if (LatestTick < pending.WaitForTick || !transport.Send(pending.Packet, reliable: true))
                    break;
                pending.Sent = true;
                if (!pending.Historical)
                    TraceAction(ActionTraceStage.TransportAccepted, pending, LatestTick);
            }
        }
        if (targetTick >= _nextMoveTick && _moveSequence < ulong.MaxValue && (pose is null || _poseCorrection is null))
        {
            var move = new Move { Epoch = _epoch, Sequence = _moveSequence + 1, X = direction.X, Z = direction.Z };
            if (pose is { } point)
                move.Position = new SpatialPosition { X = point.X, Y = point.Y, Z = point.Z };
            if (transport.Send(new Packet { Move = move }.ToByteArray(), reliable: false))
            {
                _moveSequence++;
                if (pose is { } sent)
                {
                    if (_sentPoses.Count >= _options.PredictionHistoryTicks)
                        _sentPoses.Dequeue();
                    _sentPoses.Enqueue((_moveSequence, sent));
                }
            }
            _nextMoveTick = targetTick + _moveInterval;
        }
        if (now >= _nextPing)
        {
            var ping = new Ping { Epoch = _epoch, Nonce = ++_pingId, ObservedSnapshotTick = LatestTick };
            if (ping.Nonce == 0)
                ping.Nonce = ++_pingId;
            if (transport.Send(new Packet { Ping = ping }.ToByteArray(), reliable: false))
                _probes.Sent(ping.Nonce, now);
            _nextPing = now + _options.PingInterval.TotalSeconds;
        }
        _outputs.Advance(Math.Max(_movement.Tick, LatestTick), _hasPendingPredictionInput);
        PublishOutputChanges();
    }

    private void Fail(string error, bool invalidateResume = false)
    {
        Error = error;
        _resumeInvalidated |= invalidateResume;
        StopReconnect();
        CloseTransport();
        State = ClientState.Failed;
        if (!CanResume)
            AbandonPredictions();
    }

    private void AbandonPredictions()
    {
        _stepInputs.Reset();
        _actionHistory = null;
        _outputs.Reset();
        var abandoned = _pending.FindAll(pending => pending.Predicted);
        foreach (var pending in _pending)
            pending.Reply?.TrySetCanceled();
        _pending.Clear();
        foreach (var pending in abandoned)
            ReportPrediction(pending, PredictionStatus.Uncertain);
        PublishOutputChanges();
    }

    private void ReportPrediction(PendingAction pending, PredictionStatus status)
    {
        if (pending.Predicted)
            PredictionChanged?.Invoke(new ActionPrediction(pending.Sequence, pending.Kind, status));
    }

    private sealed class PendingAction(ulong sequence, uint kind, ulong issuedTick, byte[] packet, bool predicted = false,
        TaskCompletionSource<ActionReceipt>? reply = null)
    {
        internal ulong Sequence { get; } = sequence;
        internal uint Kind { get; } = kind;
        internal ulong IssuedTick { get; } = issuedTick;
        internal bool Predicted { get; } = predicted;
        internal byte[] Packet { get; } = packet;
        internal TaskCompletionSource<ActionReceipt>? Reply { get; } = reply;
        internal bool Sent { get; set; }
        internal bool Historical { get; init; }
        internal ulong WaitForTick { get; set; }
    }
}
