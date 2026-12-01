using System.Diagnostics;
using System.Globalization;
using System.Text.Json;
using Astra.Network;
using Astra.Network.Wire;

internal sealed class RoomLoad
{
    private static readonly JsonSerializerOptions Json = new() { PropertyNamingPolicy = JsonNamingPolicy.SnakeCaseLower };
    private static readonly TimeSpan AttemptLimit = TimeSpan.FromSeconds(12);
    private const string TestPlot = "1";

    private readonly Seat[] _seats;
    private readonly string _mode;
    private readonly string _label;
    private readonly TimeSpan _arrival;
    private readonly bool _failFirst;
    private readonly Stopwatch _clock = Stopwatch.StartNew();
    private readonly HashSet<uint> _actors = [];
    private string _stage = "setup";
    private BackendRoom? _room;
    private DateTimeOffset _udpCredentialExpiry;
    private DateTimeOffset _nextFarmTend;
    private bool _farmHasCrop;
    private long _joinTime;
    private long _measureTime;
    private ulong _epoch;
    private bool _drive;

    private RoomLoad(string origin, string mode, int count, int arrival, bool failFirst, int index)
    {
        _mode = mode;
        _label = $"Load {index} {Guid.NewGuid():N}"[..25];
        _arrival = TimeSpan.FromMilliseconds(arrival);
        _failFirst = failFirst;
        _seats = Enumerable.Range(1, count).Select(number => new Seat(new BackendClient(origin), number)).ToArray();
    }

    internal static async Task RunAsync(string[] args)
    {
        RoomLoad? run = null;
        try
        {
            if (args.Length != 7 || args[2] is not ("expedition" or "farm" or "arena") ||
                !int.TryParse(args[3], NumberStyles.None, CultureInfo.InvariantCulture, out var count) || count is < 1 or > 64 ||
                !int.TryParse(args[4], NumberStyles.None, CultureInfo.InvariantCulture, out var arrival) || arrival > 60_000 ||
                args[5] is not ("0" or "1") ||
                !int.TryParse(args[6], NumberStyles.None, CultureInfo.InvariantCulture, out var index))
                throw new LoadFailure("invalid_arguments");
            run = new(args[1], args[2], count, arrival, args[5] == "1", index);
            GameClient.LoadNativeLibrary(Path.Combine(AppContext.BaseDirectory, "astra_native.dll"));
            await run.ExecuteAsync();
        }
        catch (Exception error)
        {
            if (run is not null)
                await run.CleanupAfterFailureAsync();
            Emit(new { Event = "failure", Stage = run?._stage ?? "setup", Code = ErrorCode(error), Seat = (error as LoadFailure)?.Seat });
            Environment.ExitCode = 1;
        }
        finally
        {
            if (run is not null)
                foreach (var seat in run._seats)
                    seat.Dispose();
        }
    }

    private async Task ExecuteAsync()
    {
        _stage = "register";
        foreach (var seat in _seats)
        {
            await RequireCommandAsync("register");
            using var budget = new CancellationTokenSource(AttemptLimit);
            try
            {
                await seat.RegisterAsync(budget.Token);
            }
            catch (Exception error)
            {
                throw new LoadFailure(ErrorCode(error), seat.Number);
            }
            Emit(new { Event = "registered", Count = seat.Number });
        }

        _stage = "join";
        await RequireCommandAsync("join");
        _joinTime = _clock.ElapsedMilliseconds;
        _drive = true;
        using (var budget = new CancellationTokenSource(AttemptLimit))
            _room = await AwaitAsync(_seats[0].Api.CreateRoomAsync(_label, _mode, true, budget.Token));
        if (_room.Capacity < _seats.Length)
            throw new LoadFailure("capacity");
        var joinAttempts = new List<Attempt>();
        foreach (var seat in _seats)
        {
            if (seat.Number != 1 && _arrival > TimeSpan.Zero)
                await AwaitAsync(Task.Delay(_arrival));
            if (_failFirst && seat.Number == 1)
            {
                await DialAsync(seat, "join", joinAttempts, invalidTicket: true);
                await DialAsync(seat, "retry", joinAttempts);
            }
            else
                await DialAsync(seat, "join", joinAttempts);
        }
        Emit(new { Event = "ready", RoomId = _room.Id, _room.Capacity, SeatsReady = _seats.Length, Attempts = joinAttempts });

        _stage = "start";
        await RequireCommandAsync("start");
        foreach (var seat in _seats)
            seat.MeasureFromNow();
        _measureTime = _clock.ElapsedMilliseconds;
        Emit(new { Event = "started" });
        if (_mode == "farm")
            await TendFarmAsync();

        var resumed = false;
        var refreshed = false;
        _stage = "stop";
        while (true)
        {
            var command = await ReadMeasuredCommandAsync();
            switch (command)
            {
                case "resume" when !resumed && !refreshed:
                    _stage = "resume";
                    await CycleAsync("resume");
                    resumed = true;
                    break;
                case "fresh" when !refreshed:
                    _stage = "fresh";
                    await CycleAsync("fresh");
                    refreshed = true;
                    break;
                case "stop":
                    _drive = false;
                    var metrics = _seats.Select(seat => seat.Measurement()).ToArray();
                    var roomId = _room.Id;
                    Emit(new { Event = "result", RoomId = roomId, ElapsedMs = _clock.ElapsedMilliseconds - _measureTime, Seats = metrics });
                    _stage = "leave";
                    await RequireCommandAsync("leave");
                    await CloseAsync();
                    Emit(new { Event = "left", RoomId = roomId });
                    return;
                default:
                    throw new LoadFailure("unexpected_command");
            }
            _stage = "stop";
        }
    }

    private async Task TendFarmAsync()
    {
        var owner = _seats[0];
        var operation = _farmHasCrop ? "harvest" : "plant";
        var before = _seats.Select(seat => seat.RecordChanges).ToArray();
        using var budget = new CancellationTokenSource(AttemptLimit);
        var receipt = await AwaitAsync(owner.Api.TendFarmAsync(_room!.Id, owner.Character, TestPlot,
            operation, Guid.NewGuid().ToString("N"), budget.Token));
        if (receipt.Plot != TestPlot || receipt.Operation != operation || receipt.Revision == 0)
            throw new LoadFailure("farm_receipt", owner.Number);
        var deadline = _clock.Elapsed + AttemptLimit;
        var expectedPlanter = _farmHasCrop ? null : owner.Character;
        while (_seats.FirstOrDefault(seat => seat.RecordChanges <= before[seat.Number - 1] ||
            seat.Plot?.Planter != expectedPlanter) is { } pending)
        {
            if (_clock.Elapsed >= deadline)
                throw new LoadFailure("farm_patch_timeout", pending.Number);
            await PumpAsync();
        }
        _farmHasCrop = !_farmHasCrop;
        _nextFarmTend = _farmHasCrop
            ? owner.Plot!.ReadyAt.AddMilliseconds(250)
            : DateTimeOffset.UtcNow;
    }

    private async Task DialAsync(Seat seat, string phase, List<Attempt> attempts, bool invalidTicket = false)
    {
        var probe = new Probe(seat, phase, _clock.ElapsedMilliseconds, invalidTicket);
        using var budget = new CancellationTokenSource(AttemptLimit);
        try
        {
            var grant = await AwaitAsync(seat.Api.ReserveAsync(_room!.Id, seat.Character, budget.Token));
            await PrepareUdpAsync(seat, grant.Room.Node, budget.Token);
            seat.Connect(grant, invalidTicket);
        }
        catch (Exception error)
        {
            Settle(probe, attempts, ErrorCode(error));
            throw new LoadFailure(ErrorCode(error), seat.Number);
        }
        await WaitForProbesAsync([probe], attempts);
        if (invalidTicket)
            seat.DetachClient();
    }

    private async Task CycleAsync(string phase)
    {
        var resume = phase == "resume";
        var start = _clock.ElapsedMilliseconds;
        var probes = _seats.Select(seat => new Probe(seat, phase, start)).ToArray();
        var attempts = new List<Attempt>();
        foreach (var seat in _seats)
            seat.ExpectActive = false;
        using var budget = new CancellationTokenSource(AttemptLimit);
        if (resume)
        {
            await PrepareUdpAsync(_seats[0], _room!.Node, budget.Token);
            foreach (var seat in _seats)
                seat.Client!.Disconnect();
        }
        else
        {
            foreach (var seat in _seats)
                seat.DetachClient();
            await LeaveForFreshAsync(probes, attempts, budget.Token);
            await PrepareUdpAsync(_seats[0], _room!.Node, budget.Token);
        }
        LoadFailure? failure = null;
        foreach (var probe in probes)
        {
            try
            {
                if (resume)
                    probe.Seat.Client!.Reconnect();
                else
                    probe.Grant = probe.Seat.Api.ReserveAsync(_room!.Id, probe.Seat.Character, budget.Token);
            }
            catch (Exception error)
            {
                var code = ErrorCode(error);
                Settle(probe, attempts, code);
                failure ??= new LoadFailure(code, probe.Seat.Number);
            }
        }
        await WaitForProbesAsync(probes, attempts);
        if (failure is not null)
            throw failure;
        Emit(new { Event = "phase", Phase = phase, Attempts = attempts });
    }

    private async Task LeaveForFreshAsync(Probe[] probes, List<Attempt> attempts, CancellationToken stop)
    {
        var leaves = _seats.Select(seat => seat.Api.LeaveAsync(_room!.Id, seat.Character, stop)).ToArray();
        try
        {
            await AwaitAsync(Task.WhenAll(leaves));
        }
        catch
        {
            LoadFailure? failure = null;
            for (var i = 0; i < leaves.Length; i++)
            {
                var code = leaves[i].IsCompletedSuccessfully ? "fresh_aborted" :
                    ErrorCode(leaves[i].Exception?.GetBaseException() ?? new TaskCanceledException());
                Settle(probes[i], attempts, code);
                if (!leaves[i].IsCompletedSuccessfully)
                    failure ??= new LoadFailure(code, probes[i].Seat.Number);
            }
            throw failure ?? new LoadFailure("fresh_aborted");
        }
    }

    private async Task PrepareUdpAsync(Seat seat, BackendNode node, CancellationToken stop)
    {
        if (_udpCredentialExpiry <= DateTimeOffset.UtcNow.AddSeconds(20))
            _udpCredentialExpiry = await AwaitAsync(seat.Api.PrepareUdpAsync(node, stop));
    }

    private async Task WaitForProbesAsync(Probe[] probes, List<Attempt> attempts)
    {
        LoadFailure? failure = null;
        while (probes.Any(probe => !probe.Settled))
        {
            await PumpAsync();
            foreach (var probe in probes)
            {
                if (probe.Settled)
                    continue;
                var code = ProbeOutcome(probe);
                if (code is null)
                    continue;
                Settle(probe, attempts, code.Length == 0 ? null : code);
                if (code.Length != 0 && code != "invalid_ticket")
                    failure ??= new LoadFailure(code, probe.Seat.Number);
            }
        }
        if (failure is not null)
            throw failure;
    }

    // An empty outcome is success. A null outcome means the seat is still awaiting authority.
    private string? ProbeOutcome(Probe probe)
    {
        if (probe.Grant is { } grant)
        {
            if (!grant.IsCompleted)
                return _clock.ElapsedMilliseconds - probe.Start >= AttemptLimit.TotalMilliseconds ? "operation_timeout" : null;
            probe.Grant = null;
            try
            {
                probe.Seat.Connect(grant.GetAwaiter().GetResult(), invalidTicket: false);
            }
            catch (Exception error)
            {
                return ErrorCode(error);
            }
        }
        var client = probe.Seat.Client!;
        if (client.State is ClientState.Failed or ClientState.Disconnected)
            return probe.InvalidTicket && client.ServerFailure == FailureCode.Unauthorized
                ? "invalid_ticket" : NetworkCode(client);
        if (client.State != ClientState.Active)
            return _clock.ElapsedMilliseconds - probe.Start >= AttemptLimit.TotalMilliseconds ? "connect_timeout" : null;
        if (probe.InvalidTicket)
            return "invalid_ticket_accepted";
        if (client.ActorId == 0 || client.Epoch == 0 || _epoch != 0 && client.Epoch != _epoch)
            return "seat_identity";
        if (!client.RecordsReady || probe.Seat.Baselines <= probe.Baselines || client.LatestTick <= probe.Seat.LastBaselineTick ||
            client.LastMoveAcknowledged <= probe.MoveAck || client.LastInputAcknowledged <= probe.InputAck)
            return _clock.ElapsedMilliseconds - probe.Start >= AttemptLimit.TotalMilliseconds ? "authority_timeout" : null;
        var token = client.CopyResumeToken();
        if (token.Length != 32 ||
            (probe.Phase == "resume"
                ? client.ActorId != probe.Actor || !token.AsSpan().SequenceEqual(probe.Token)
                : _actors.Contains(client.ActorId) || token.AsSpan().SequenceEqual(probe.Token)))
            return "seat_identity";
        if (probe.Phase != "resume")
            _actors.Add(client.ActorId);
        _epoch = client.Epoch;
        probe.Seat.ExpectActive = true;
        return "";
    }

    private void Settle(Probe probe, List<Attempt> attempts, string? code)
    {
        probe.Settled = true;
        var attempt = new Attempt(probe.Seat.Number, probe.Phase, probe.Start - _joinTime,
            _clock.ElapsedMilliseconds - probe.Start, code is null, code);
        attempts.Add(attempt);
        Emit(new { Event = "attempt", Attempt = attempt });
    }

    private async Task CloseAsync()
    {
        using var budget = new CancellationTokenSource(AttemptLimit);
        foreach (var seat in _seats)
            seat.ExpectActive = false;
        await AwaitAsync(Task.WhenAll(_seats.Select(seat => seat.Api.LeaveAsync(_room!.Id, seat.Character, budget.Token))));
        await AwaitAsync(_seats[0].Api.CloseRoomAsync(_room!.Id, budget.Token));
        foreach (var seat in _seats)
            seat.DetachClient();
        _room = null;
    }

    private async Task CleanupAfterFailureAsync()
    {
        if (_room is null)
            return;
        using var budget = new CancellationTokenSource(TimeSpan.FromSeconds(4));
        try
        {
            await _seats[0].Api.CloseRoomAsync(_room.Id, budget.Token);
        }
        catch (Exception)
        {
            // Report the primary failure even if the room was already shut down or cannot be reached.
        }
    }

    // Console.In is a synchronized reader and its async methods may block the SDK pump.
    private static Task<string?> NextCommand() => Task.Run(Console.ReadLine);

    private async Task<string?> ReadMeasuredCommandAsync()
    {
        var pending = NextCommand();
        while (!pending.IsCompleted)
        {
            if (_mode == "farm" && DateTimeOffset.UtcNow >= _nextFarmTend)
                await TendFarmAsync();
            else
                await PumpAsync();
        }
        return await pending;
    }

    private async Task RequireCommandAsync(string expected)
    {
        if (await AwaitAsync(NextCommand()) != expected)
            throw new LoadFailure("unexpected_command");
    }

    private async Task<T> AwaitAsync<T>(Task<T> task)
    {
        await AwaitAsync((Task)task);
        return await task;
    }

    private async Task AwaitAsync(Task task)
    {
        while (!task.IsCompleted)
            await PumpAsync();
        await task;
    }

    private async Task PumpAsync()
    {
        foreach (var seat in _seats)
            seat.Pump(_clock.ElapsedMilliseconds, _drive, _mode);
        await Task.Delay(5);
    }

    private static void Emit<T>(T value) => Console.WriteLine("LOAD " + JsonSerializer.Serialize(value, Json));

    private static string NetworkCode(GameClient client) => client.ServerFailure is { } failure
        ? "network_" + JsonNamingPolicy.SnakeCaseLower.ConvertName(failure.ToString())
        : client.Error == "Join timed out." ? "connect_timeout" : "connection_lost";

    private static string ErrorCode(Exception error) => error switch
    {
        LoadFailure failure => failure.Code,
        BackendException backend => $"http_{(int)backend.Status}",
        HttpRequestException => "http_connection",
        OperationCanceledException => "operation_timeout",
        TimeoutException => "operation_timeout",
        ArgumentException => "invalid_arguments",
        DllNotFoundException or EntryPointNotFoundException => "native_library",
        IOException => "connection_io",
        JsonException => "invalid_response",
        _ => "unexpected_error",
    };

    private sealed class LoadFailure(string code, int? seat = null) : Exception(code)
    {
        public string Code { get; } = code;
        public int? Seat { get; } = seat;
    }

    private sealed record Attempt(int Seat, string Phase, long StartedMs, long DurationMs, bool Ok, string? Code);

    private sealed class Probe(Seat seat, string phase, long start, bool invalidTicket = false)
    {
        public Seat Seat { get; } = seat;
        public string Phase { get; } = phase;
        public long Start { get; } = start;
        public bool InvalidTicket { get; } = invalidTicket;
        public uint Actor { get; } = seat.Client?.ActorId ?? 0;
        public byte[] Token { get; } = seat.Client?.CopyResumeToken() ?? [];
        public int Baselines { get; } = seat.Baselines;
        public ulong MoveAck { get; } = phase == "resume" ? seat.Client!.LastMoveAcknowledged : 0;
        public ulong InputAck { get; } = phase == "resume" ? seat.Client!.LastInputAcknowledged : 0;
        public bool Settled { get; set; }
        public Task<BackendGrant>? Grant { get; set; }
    }

    private sealed record Measurements(int Seat, long Snapshots, ulong Inputs, long Movements, long RecordChanges,
        ApplicationTraffic Traffic)
    {
        public LatencySample[] Confirmations { get; init; } = [];
    }

    private sealed record LatencySample(string Kind, uint Actor, string? Authority, ulong Sequence, ulong Tick,
        long StartedMs, long DurationMs, string? Result);

    private sealed class Seat(BackendClient api, int number) : IDisposable
    {
        public BackendClient Api { get; } = api;
        public int Number { get; } = number;
        public string Character { get; private set; } = "";
        public GameClient? Client { get; private set; }
        public FarmCrop? Plot => _farm?.GetPlot(TestPlot);
        public bool ExpectActive { get; set; }
        public int Baselines { get; private set; }
        public ulong LastBaselineTick { get; private set; }
        public long RecordChanges => _recordChanges;
        private readonly TrafficDelta _traffic = new();
        private long _snapshots, _movements, _recordChanges, _nextStep;
        private ulong _inputs, _lastInputAck;
        private Position? _lastPosition;
        private Measurements _start = new(number, 0, 0, 0, 0, default);
        private readonly Queue<LatencySample> _confirmations = new();
        private (ulong Sequence, long Started) _inputProbe, _actionProbe;
        private long _pumpTime, _measureStarted, _nextInputProbe, _nextActionProbe;
        private string? _authority;
        private bool _measuring;
        private FarmRoomState? _farm;

        public async Task RegisterAsync(CancellationToken stop)
        {
            var name = $"Load seat {Number}";
            var username = Guid.NewGuid().ToString("N");
            var password = Guid.NewGuid().ToString("N");
            await Api.RegisterAsync(username, name, password, stop: stop);
            await Api.LoginAsync(username, password, stop);
            Character = (await Api.PlayerSaveAsync(stop)).ProtagonistId;
        }

        public void Connect(BackendGrant grant, bool invalidTicket)
        {
            var node = grant.Room.Node;
            _authority = grant.AuthorityGeneration;
            Client = new(new ClientOptions { AllowDirectIp = node.DirectIp, ExpectedUdpHost = node.DirectIp ? null : node.UdpIdentity,
                MapCollision = Api.CreateMapCollision(grant.Map) });
            if (grant.Room.Mode == "farm")
                _farm = new(Client);
            Client.AuthorityUpdated += Observe;
            var ticket = grant.GetTicketBytes();
            if (invalidTicket)
                ticket[0] ^= 0x80;
            Client.Connect(node.Udp, grant.Room.Id, ticket);
        }

        public void Pump(long milliseconds, bool drive, string mode)
        {
            if (Client is not { } client)
                return;
            var direction = default(MoveDirection);
            if (drive && client.State == ClientState.Active)
            {
                if (mode == "expedition" && _lastPosition is { } position)
                {
                    // Sweep near camp so every seat keeps producing movement without winding into blockers.
                    var targetX = (milliseconds / 430 + Number) % 2 == 0 ? -1100 : 100;
                    var targetZ = -100 * (Number % 7);
                    direction = new(Math.Abs(targetX - position.X) > 120 ? Math.Sign(targetX - position.X) : 0,
                        Math.Abs(targetZ - position.Z) > 120 ? Math.Sign(targetZ - position.Z) : 0);
                }
                else if (mode == "arena" && _lastPosition is { } actor)
                {
                    direction = new(Math.Abs(actor.X) > 220 ? -Math.Sign(actor.X) : 0, 0);
                    if (_measuring && _actionProbe.Sequence == 0 && milliseconds >= _nextActionProbe &&
                        client.TryQueueAction(1, [], out var action))
                    {
                        _actionProbe = (action, milliseconds);
                        _nextActionProbe = milliseconds + 500;
                    }
                }
                if (milliseconds >= _nextStep && client.TryQueueStepInput(client.PredictedTick, [0x21], out var input))
                {
                    _nextStep = milliseconds + 90;
                    if (_measuring && _inputProbe.Sequence == 0 && milliseconds >= _nextInputProbe)
                    {
                        _inputProbe = (input, milliseconds);
                        _nextInputProbe = milliseconds + 1000;
                    }
                }
            }
            _pumpTime = milliseconds;
            client.Update(direction);
            if (_actionProbe.Sequence != 0)
                foreach (var result in client.Results)
                {
                    if (result.Sequence != _actionProbe.Sequence)
                        continue;
                    Record("action", _actionProbe, result.Tick, result.Code.ToString());
                    _actionProbe = default;
                    break;
                }
            if (ExpectActive && client.State is ClientState.Failed or ClientState.Disconnected)
                throw new LoadFailure(NetworkCode(client), Number);
        }

        private void Observe(AuthorityUpdate update)
        {
            if (_inputProbe.Sequence != 0 && update.ConsumedInputSequence >= _inputProbe.Sequence)
            {
                Record("input", _inputProbe, update.Tick, null);
                _inputProbe = default;
            }
            if (update.Stream == AuthorityStream.Records)
            {
                if (!update.Baseline)
                    _recordChanges++;
                return;
            }
            if (update.Stream != AuthorityStream.Snapshot)
                return;
            if (update.Baseline)
            {
                Baselines++;
                LastBaselineTick = update.Tick;
                _lastPosition = null;
            }
            else
                _snapshots++;
            _inputs += update.ConsumedInputSequence - _lastInputAck;
            _lastInputAck = update.ConsumedInputSequence;
            foreach (var actor in Client!.LatestActors)
            {
                if (actor.Id != Client.ActorId)
                    continue;
                if (_lastPosition is { } previous && previous != actor.Position)
                    _movements++;
                _lastPosition = actor.Position;
                break;
            }
        }

        private Measurements Totals() => new(Number, _snapshots, _inputs, _movements, _recordChanges,
            _traffic.Total(Client?.ApplicationTraffic ?? default));

        public void MeasureFromNow()
        {
            _start = Totals();
            _measureStarted = _pumpTime;
            _measuring = true;
        }

        private void Record(string kind, (ulong Sequence, long Started) probe, ulong tick, string? result)
        {
            if (_confirmations.Count == 1024)
                _confirmations.Dequeue();
            _confirmations.Enqueue(new(kind, Client!.ActorId, _authority, probe.Sequence, tick,
                probe.Started - _measureStarted, _pumpTime - probe.Started, result));
        }

        public Measurements Measurement()
        {
            var current = Totals();
            return new(Number, current.Snapshots - _start.Snapshots, current.Inputs - _start.Inputs,
                current.Movements - _start.Movements, current.RecordChanges - _start.RecordChanges,
                TrafficDelta.Subtract(current.Traffic, _start.Traffic)) { Confirmations = _confirmations.ToArray() };
        }

        public void DetachClient()
        {
            if (Client is not { } client)
                return;
            _farm?.Dispose();
            _farm = null;
            client.AuthorityUpdated -= Observe;
            client.Dispose();
            _traffic.Add(client.ApplicationTraffic);
            Client = null;
            _lastInputAck = 0;
            _inputProbe = _actionProbe = default;
        }

        public void Dispose()
        {
            DetachClient();
            Api.Dispose();
        }
    }

    private sealed class TrafficDelta
    {
        private ApplicationTraffic _closed;
        public void Add(ApplicationTraffic traffic) => _closed = _closed.Add(traffic);
        public ApplicationTraffic Total(ApplicationTraffic current) => _closed.Add(current);
        public static ApplicationTraffic Subtract(ApplicationTraffic current, ApplicationTraffic start) => new(
            current.SentReliableMessages - start.SentReliableMessages,
            current.SentReliableBytes - start.SentReliableBytes,
            current.SentUnreliableMessages - start.SentUnreliableMessages,
            current.SentUnreliableBytes - start.SentUnreliableBytes,
            current.ReceivedReliableMessages - start.ReceivedReliableMessages,
            current.ReceivedReliableBytes - start.ReceivedReliableBytes,
            current.ReceivedUnreliableMessages - start.ReceivedUnreliableMessages,
            current.ReceivedUnreliableBytes - start.ReceivedUnreliableBytes);
    }
}
