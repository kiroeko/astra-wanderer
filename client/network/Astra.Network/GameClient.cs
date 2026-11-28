using System.Collections.ObjectModel;
using System.Diagnostics;
using System.Runtime.InteropServices;
using Astra.Network.Wire;
using Google.Protobuf;

namespace Astra.Network;

/// <summary>Drive the client from the Godot main thread or another serial game loop.</summary>
public sealed class GameClient : IDisposable
{
    private const uint ProtocolVersion = 1;
    private const int MaxPayloadBytes = 512;
    private readonly ClientOptions _options;
    private readonly MovementPredictor _movement;
    private RemoteTimeline _remote;
    private bool _stampExtrapolation;
    private readonly HeartbeatProbes _probes;
    private readonly SnapshotTiming _snapshotTiming;
    private readonly StepInputQueue _stepInputs = new();
    private readonly List<PendingAction> _pending = [];
    private readonly List<ActionReceipt> _results = [];
    private readonly List<WorldNotice> _events = [];
    private readonly Dictionary<RoomRecordKey, ReadOnlyMemory<byte>> _records = [];
    private readonly Stopwatch _time = Stopwatch.StartNew();
    private NativeTransport? _transport;
    private ServerClock? _clock;
    private SnapshotFrame? _latest;
    private ByteString _token = ByteString.Empty;
    private string _address = "";
    private string _room = "";
    private byte[]? _joinPacket;
    private double _joinDeadline;
    private ulong _epoch;
    private ulong _baselineTick;
    private ulong _eventTick;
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
    private bool _disposed;

    public GameClient(ClientOptions? options = null, Func<ActorState, MoveDirection, Position>? movement = null)
    {
        _options = options ?? new ClientOptions();
        _options.Validate();
        _movement = new MovementPredictor(_options, movement ?? (_options.Map is { } map
            ? NativeTransport.MapMovement(map)
            : NativeTransport.StepMove));
        _remote = new RemoteTimeline(_options.SnapshotHistorySize, _options.ExtrapolationTicks);
        _probes = new HeartbeatProbes(_options.ProbeTimeout);
        _snapshotTiming = new SnapshotTiming(_options);
        Records = new ReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>>(_records);
    }

    public ClientState State { get; private set; }
    public FailureCode? ServerFailure { get; private set; }
    public int TransportReason { get; private set; }
    public string? Error { get; private set; }
    public uint ActorId { get; private set; }
    public uint TickRate => _rate;
    public ulong Epoch => _epoch;
    public ulong LatestTick => _latest?.Tick ?? 0;
    public ulong PredictedTick => _movement.Tick;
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
    public TimeSpan? LastPongAge => _probes.LastReceived is { } received
        ? TimeSpan.FromSeconds(_time.Elapsed.TotalSeconds - received) : null;
    public bool RoomTimedOut { get; private set; }
    public ulong Corrections => _movement.CorrectionCount;
    public ulong ReplayedTicks => _movement.ReplayedTicks;
    public int PendingActions => _pending.Count;
    public ReadOnlySpan<ActorState> LatestActors => _latest?.Actors;
    // Results and events belong to the most recent Update.
    public ReadOnlySpan<ActionReceipt> Results => CollectionsMarshal.AsSpan(_results);
    public ReadOnlySpan<WorldNotice> Events => CollectionsMarshal.AsSpan(_events);
    public IReadOnlyDictionary<RoomRecordKey, ReadOnlyMemory<byte>> Records { get; }
    public ulong RecordsTick { get; private set; }
    public ulong RecordsInputAcknowledged { get; private set; }
    public event System.Action<ActionPrediction>? PredictionChanged;
    /// <summary>Reports each new predicted tick during Update.</summary>
    public event System.Action<PredictionStep>? PredictionStepped;
    /// <summary>Reports an applied baseline, snapshot or record patch during Update.</summary>
    public event System.Action<AuthorityUpdate>? AuthorityUpdated;
    internal StateContracts? ActiveStateContracts { get; private set; }
    internal event System.Action<StateContracts?>? CheckingStateContracts;

    /// <summary>Bind the Windows DLL by path before the first connection.</summary>
    public static void LoadNativeLibrary(string path) => NativeTransport.LoadLibrary(path);

    /// <summary>Drop the process's UDP trust and identity when no socket is active.</summary>
    public static void ResetUdpCredentials() => NativeTransport.ResetUdpCredentials();

    public byte[] CopyResumeToken() => _token.ToByteArray();

    /// <summary>Start a fresh join or restore a saved seat with its resume token.</summary>
    public void Connect(string address, string room, ReadOnlySpan<byte> ticket,
        ReadOnlySpan<byte> resumeToken = default)
    {
        ObjectDisposedException.ThrowIf(_disposed, this);
        if (string.IsNullOrEmpty(address) || address.Contains('\0') || string.IsNullOrEmpty(room) ||
            room.Length > 64 || ticket.Length > 2048 ||
            !resumeToken.IsEmpty && (resumeToken.Length != 32 || !ticket.IsEmpty))
            throw new ArgumentException("Invalid address, room or credentials.");
        _address = address;
        _room = room;
        _token = ByteString.CopyFrom(resumeToken);
        _epoch = _actionSequence = 0;
        ActorId = 0;
        _latest = null;
        Disconnect();
        AbandonPredictions();
        StartConnection(ByteString.CopyFrom(ticket));
    }

    /// <summary>Resume this instance's seat and retry unresolved actions with their original sequences.</summary>
    public void Reconnect()
    {
        ObjectDisposedException.ThrowIf(_disposed, this);
        if (_token.IsEmpty)
            throw new InvalidOperationException("The server has not issued a resume token.");
        StartConnection(ByteString.Empty);
    }

    private void StartConnection(ByteString ticket)
    {
        Disconnect();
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
        Error = null;
        TransportReason = 0;
        _transport = NativeTransport.Connect(_address, _options.AllowDirectIp, _options.ExpectedUdpHost);
        _joinDeadline = _time.Elapsed.TotalSeconds + _options.JoinTimeout.TotalSeconds;
        State = ClientState.Connecting;
    }

    public void Disconnect()
    {
        _transport?.Dispose();
        _transport = null;
        _records.Clear();
        RecordsTick = 0;
        RecordsInputAcknowledged = 0;
        ActiveStateContracts = null;
        State = ClientState.Disconnected;
    }

    public void Dispose()
    {
        Disconnect();
        _disposed = true;
        AbandonPredictions();
    }

    public bool TryQueueAction(uint kind, ReadOnlySpan<byte> payload, out ulong sequence) =>
        TryQueueAction(kind, payload, predicted: false, out sequence);

    /// <summary>Queue one mode-defined fixed-step sample. A full window returns false without allocating a sequence.</summary>
    public bool TryQueueStepInput(ulong clientTick, ReadOnlySpan<byte> payload, out ulong sequence)
    {
        sequence = 0;
        return State == ClientState.Active && _stepInputs.TryQueue(clientTick, payload, out sequence);
    }

    /// <summary>Start a local effect and reconcile it with the authoritative action receipt.</summary>
    public bool TryQueuePredictedAction(uint kind, ReadOnlySpan<byte> payload, out ulong sequence) =>
        TryQueueAction(kind, payload, predicted: true, out sequence);

    private bool TryQueueAction(uint kind, ReadOnlySpan<byte> payload, bool predicted, out ulong sequence)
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
            IssuedTick = Math.Max(LatestTick, _movement.Tick) + 1,
            ViewTick = (ulong)_remote.RenderTick,
            Payload = ByteString.CopyFrom(payload),
            View = _remote.CaptureView(_stampExtrapolation),
        };
        var pending = new PendingAction(sequence, kind, predicted, new Packet { Action = action }.ToByteArray());
        _pending.Add(pending);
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

    public void Update(MoveDirection direction = default)
    {
        ObjectDisposedException.ThrowIf(_disposed, this);
        _results.Clear();
        _events.Clear();
        var transport = _transport;
        if (transport is null)
            return;
        var now = _time.Elapsed.TotalSeconds;
        var delta = now - _lastUpdate;
        _lastUpdate = now;
        try
        {
            if (State == ClientState.Active)
                _movement.Decay(delta);
            NativeTransport.Pump();
            ReadPackets(transport, now);
            if (State == ClientState.Joining && _joinPacket is not null && transport.Send(_joinPacket, reliable: true))
                _joinPacket = null;
            if (State == ClientState.Active)
            {
                _probes.Expire(now);
                if (_options.RoomIdleTimeout != TimeSpan.Zero && now - _lastRoomActivity >= _options.RoomIdleTimeout.TotalSeconds)
                {
                    RoomTimedOut = true;
                    Error = "No authoritative room traffic within the application timeout.";
                    Disconnect();
                }
                else
                    UpdateActive(transport, direction.Normalized, now, delta);
            }
            else if ((State == ClientState.Connecting || State == ClientState.Joining) && now >= _joinDeadline)
                Fail("Join timed out.");
        }
        catch (InvalidProtocolBufferException)
        {
            Fail("Malformed Astra network packet.");
        }
        catch (InvalidDataException exception)
        {
            Fail(exception.Message);
        }
        catch (IOException exception)
        {
            Error = exception.Message;
            Disconnect();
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
                    Disconnect();
                    return;
                case 3:
                    Receive(Packet.Parser.ParseFrom(payload), now);
                    if (_transport is null)
                        return;
                    break;
            }
        }
    }

    private void Receive(Packet packet, double now)
    {
        if (packet.Failure is { } failure)
        {
            ServerFailure = failure.Code;
            Fail($"Server refused the connection ({failure.Code}).");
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
            var frame = SnapshotFrame.FromWire(snapshot);
            _remote.Insert(frame);
            if (frame.Tick > LatestTick)
            {
                if (!frame.TryActor(ActorId, out var local))
                    throw new InvalidDataException("Local actor missing from snapshot.");
                _latest = frame;
                _lastRoomActivity = now;
                LastMoveAcknowledged = snapshot.LastMoveSequence;
                _stepInputs.Confirm(snapshot.LastInputSequence);
                _clock!.Observe(frame.Tick, now);
                _snapshotTiming.Observe(frame.Tick, now);
                _movement.Reconcile(frame.Tick, local);
                AuthorityUpdated?.Invoke(new(frame.Tick, AuthorityStream.Snapshot, false) { ConsumedInputSequence = snapshot.LastInputSequence });
            }
        }
        if (packet.Pong is { } pong && pong.Epoch == _epoch && pong.ServerTick >= _baselineTick && pong.ServerTick < (1UL << 52) &&
            _probes.Acknowledge(pong.Nonce, now, out var sent))
        {
            _clock!.Pong(pong.ServerTick, sent, now);
            _lastRoomActivity = now;
        }
        if (packet.Result is { } result && result.Epoch == _epoch && ReceiveResult(result))
            _lastRoomActivity = now;
        if (packet.Records is { } records && records.Epoch == _epoch && records.Tick > RecordsTick)
        {
            ApplyRecords(records.Tick, records.Upserts, records.Removed);
            RecordsInputAcknowledged = records.LastInputSequence;
            _lastRoomActivity = now;
            AuthorityUpdated?.Invoke(new(records.Tick, AuthorityStream.Records, false) { ConsumedInputSequence = records.LastInputSequence });
        }
        if (packet.Events is { } events && events.Epoch == _epoch && events.Tick > _eventTick)
        {
            _eventTick = events.Tick;
            _lastRoomActivity = now;
            for (var i = 0; i < events.Items.Count; i++)
            {
                var item = events.Items[i];
                _events.Add(new WorldNotice(events.Tick, i, item.Kind, item.Source, item.Target, item.Value,
                    item.Payload.Memory));
            }
        }
    }

    private void AcceptWelcome(Welcome welcome, double now)
    {
        var baseline = welcome.Baseline;
        if (welcome.Version != ProtocolVersion || welcome.Room != _room || welcome.ResumeToken.Length != 32 ||
            baseline is null || baseline.Epoch == 0 || _epoch != 0 && _epoch != baseline.Epoch ||
            welcome.TicksPerSecond is 0 or > 240 ||
            welcome.MoveIntervalTicks == 0 || welcome.MoveIntervalTicks > welcome.TicksPerSecond ||
            welcome.SnapshotIntervalTicks == 0 || welcome.SnapshotIntervalTicks > welcome.TicksPerSecond ||
            welcome.MaxPendingActions is 0 or > 127 || welcome.MaxActionLeadTicks > welcome.TicksPerSecond * 2 ||
            welcome.InputQueueSize > 128)
            throw new InvalidDataException("Invalid Astra welcome.");
        var frame = SnapshotFrame.FromWire(baseline);
        if (!frame.TryActor(welcome.ActorId, out var local) || ActorId != 0 && ActorId != welcome.ActorId)
            throw new InvalidDataException("Invalid local seat.");

        var contracts = welcome.StateContracts;
        if (contracts != null && (contracts.CalculateSize() > 8 * 1024 ||
            contracts.Collections.Select(c => c.Collection).Distinct(StringComparer.Ordinal).Count() != contracts.Collections.Count))
            throw new InvalidDataException("Invalid room state contracts.");
        CheckingStateContracts?.Invoke(contracts);
        ActiveStateContracts = contracts;
        ApplyRecords(frame.Tick, welcome.Records, Array.Empty<Wire.RecordKey>());
        RecordsInputAcknowledged = baseline.LastInputSequence;
        _latest = frame;
        _token = welcome.ResumeToken;
        ActorId = welcome.ActorId;
        _epoch = baseline.Epoch;
        _baselineTick = _eventTick = frame.Tick;
        _rate = welcome.TicksPerSecond;
        _moveInterval = welcome.MoveIntervalTicks;
        _predictionLead = Math.Min(_options.PredictionLeadTicks, welcome.MaxActionLeadTicks);
        _maxPending = welcome.MaxPendingActions;
        _moveSequence = LastMoveAcknowledged = baseline.LastMoveSequence;
        _stepInputs.Resume((int)welcome.InputQueueSize, baseline.LastInputSequence);
        _actionSequence = Math.Max(_actionSequence, welcome.LastActionSequence);
        _nextMoveTick = frame.Tick;
        _nextPing = now;
        _lastRoomActivity = now;
        _clock = new ServerClock(_rate, welcome.SnapshotIntervalTicks, frame.Tick, now);
        _snapshotTiming.Reset(_rate, frame.Tick, now);
        _movement.Reset(frame.Tick, local);
        _stampExtrapolation = welcome.HasMaxViewExtrapolationTicks;
        var maxLead = _stampExtrapolation ? Math.Min(_options.ExtrapolationTicks, welcome.MaxViewExtrapolationTicks) : _options.ExtrapolationTicks;
        _remote = new RemoteTimeline(_options.SnapshotHistorySize, maxLead);
        _remote.Reset(frame);
        foreach (var pending in _pending)
            pending.Sent = false;
        State = ClientState.Active;
        AuthorityUpdated?.Invoke(new(frame.Tick, AuthorityStream.Snapshot, true) { ConsumedInputSequence = baseline.LastInputSequence });
        AuthorityUpdated?.Invoke(new(frame.Tick, AuthorityStream.Records, true) { ConsumedInputSequence = baseline.LastInputSequence });
    }

    private void ApplyRecords(ulong tick, IList<StateRecord> upserts, IList<Wire.RecordKey> removed)
    {
        const int maximumRecords = 128;
        if (tick >= (1UL << 52) || removed.Count > maximumRecords || upserts.Count > maximumRecords)
            throw new InvalidDataException("Invalid room record patch bounds.");
        if (upserts.Count == 0 && removed.Count == 0)
        {
            RecordsTick = tick;
            return;
        }
        var applied = new HashSet<RoomRecordKey>();
        foreach (var entry in removed)
        {
            var key = ParseRecordKey(entry);
            if (!applied.Add(key) || !_records.Remove(key))
                throw new InvalidDataException("Invalid room record removal.");
        }
        foreach (var entry in upserts)
        {
            var key = ParseRecordKey(entry.Key);
            if (!applied.Add(key) || entry.Data.Length > 1024)
                throw new InvalidDataException("Invalid room record value.");
            _records[key] = entry.Data.Memory;
        }
        if (_records.Count > maximumRecords)
            throw new InvalidDataException("Room record capacity exceeded.");
        RecordsTick = tick;
    }

    private static RoomRecordKey ParseRecordKey(Wire.RecordKey? key)
    {
        if (key is null || !ValidRecordName(key.Collection, 32) || !ValidRecordName(key.Id, 48))
            throw new InvalidDataException("Invalid room record key.");
        return new RoomRecordKey(key.Collection, key.Id);
    }

    private static bool ValidRecordName(string name, int maximumLength)
    {
        if (name.Length == 0 || name.Length > maximumLength)
            return false;
        foreach (var character in name)
        {
            if (character is not (>= 'a' and <= 'z' or >= '0' and <= '9' or '-' or '_' or '.'))
                return false;
        }
        return true;
    }

    private bool ReceiveResult(ActionResult result)
    {
        var index = _pending.FindIndex(p => p.Sequence == result.Sequence);
        if (index < 0)
            return false;
        if (result.Code is ResultCode.Unspecified or ResultCode.OutOfOrder)
            throw new InvalidDataException($"Server rejected action sequence {result.Sequence}.");
        _results.Add(new ActionReceipt(result.Sequence, result.Tick, result.Code));
        var pending = _pending[index];
        _pending.RemoveAt(index);
        ReportPrediction(pending, result.Code switch
        {
            ResultCode.Applied => PredictionStatus.Confirmed,
            ResultCode.AlreadyProcessed => PredictionStatus.Uncertain,
            _ => PredictionStatus.Rejected,
        });
        return true;
    }

    private void UpdateActive(NativeTransport transport, MoveDirection direction, double now, double delta)
    {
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

        foreach (var pending in _pending)
        {
            if (!pending.Sent)
            {
                if (!transport.Send(pending.Packet, reliable: true))
                    break;
                pending.Sent = true;
            }
        }
        if (targetTick >= _nextMoveTick && _moveSequence < ulong.MaxValue)
        {
            var move = new Move { Epoch = _epoch, Sequence = _moveSequence + 1, X = direction.X, Z = direction.Z };
            if (transport.Send(new Packet { Move = move }.ToByteArray(), reliable: false))
                _moveSequence++;
            _nextMoveTick = targetTick + _moveInterval;
        }
        if (now >= _nextPing)
        {
            var ping = new Ping { Epoch = _epoch, Nonce = ++_pingId };
            if (ping.Nonce == 0)
                ping.Nonce = ++_pingId;
            if (transport.Send(new Packet { Ping = ping }.ToByteArray(), reliable: false))
                _probes.Sent(ping.Nonce, now);
            _nextPing = now + _options.PingInterval.TotalSeconds;
        }
    }

    private void Fail(string error)
    {
        Error = error;
        Disconnect();
        State = ClientState.Failed;
        if (_token.IsEmpty || ServerFailure is FailureCode.ResumeExpired or FailureCode.RoomClosed or FailureCode.RoomNotFound)
            AbandonPredictions();
    }

    private void AbandonPredictions()
    {
        _stepInputs.Reset();
        var abandoned = _pending.FindAll(pending => pending.Predicted);
        _pending.Clear();
        foreach (var pending in abandoned)
            ReportPrediction(pending, PredictionStatus.Uncertain);
    }

    private void ReportPrediction(PendingAction pending, PredictionStatus status)
    {
        if (pending.Predicted)
            PredictionChanged?.Invoke(new ActionPrediction(pending.Sequence, pending.Kind, status));
    }

    private sealed class PendingAction(ulong sequence, uint kind, bool predicted, byte[] packet)
    {
        internal ulong Sequence { get; } = sequence;
        internal uint Kind { get; } = kind;
        internal bool Predicted { get; } = predicted;
        internal byte[] Packet { get; } = packet;
        internal bool Sent { get; set; }
    }
}
