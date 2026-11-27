using System.Net;
using System.Text;
using Astra.Network;
using Astra.Network.Wire;
using Godot;

namespace Astra.Game;

public partial class ArenaClient : Node2D
{
    private const uint DummyId = 1u << 31;
    private const float TilePixels = 82;
    private const float GroundDepth = 0.74f;

    private enum ArenaAction : uint { Melee = 1, AttackBuff = 2 }
    private enum ArenaEvent : uint { Windup = 1, Hit = 2, Miss = 3 }

    private ArenaHud _hud = null!;
    private ArenaFighter _player = null!;
    private ArenaFighter _dummy = null!;
    private Camera2D _camera = null!;
    private GameClient? _client;
    private JoinDetails _lastJoin;
    private ClientState _previousState;
    private readonly Dictionary<ulong, ArenaAction> _pending = new();
    private bool _sessionFinished;

    public override void _Ready()
    {
        _hud = GetNode<ArenaHud>("Interface/HUD");
        _player = GetNode<ArenaFighter>("Fighters/Marin");
        _dummy = GetNode<ArenaFighter>("Fighters/SparringDummy");
        _camera = GetNode<Camera2D>("Camera");
        _hud.ConnectRequested += Join;
        _hud.LeaveRequested += Leave;
        _hud.AttackRequested += () => QueueAction(ArenaAction.Melee);
        _hud.BuffRequested += () => QueueAction(ArenaAction.AttackBuff);
        RegisterInput();
        ReadLaunchArguments();
    }

    public override void _ExitTree() => _client?.Dispose();

    public override void _Process(double delta)
    {
        if (_client is null)
            return;

        var movement = _client.State == ClientState.Active && !_sessionFinished
            ? Input.GetVector("arena_left", "arena_right", "arena_up", "arena_down")
            : Vector2.Zero;
        _client.Update(new MoveDirection(Math.Sign(movement.X), Math.Sign(movement.Y)));
        HandleConnectionState();
        if (_client.State != ClientState.Active)
            return;

        UpdateFighters(movement);
        if (Input.IsActionJustPressed("arena_attack"))
            QueueAction(ArenaAction.Melee);
        if (Input.IsActionJustPressed("arena_buff"))
            QueueAction(ArenaAction.AttackBuff);

        ApplyNotices();
        _hud.TickFeedback(delta);
    }

    private void Join()
    {
        if (_client?.State is ClientState.Connecting or ClientState.Joining or ClientState.Active)
            return;

        var address = _hud.Address.Trim();
        var room = _hud.Room.Trim();
        var ticket = _hud.Ticket;
        if (!IPEndPoint.TryParse(address, out var endpoint) || endpoint.Port == 0 || room.Length == 0)
        {
            _hud.ShowConnection("填入带端口的 IP 地址和房间名。", false, false);
            return;
        }

        var join = new JoinDetails(endpoint.ToString(), room, ticket);
        try
        {
            GameClient.LoadNativeLibrary(FindNativeLibrary());
            if (join == _lastJoin && CanResume())
            {
                _client!.Reconnect();
            }
            else
            {
                _client?.Dispose();
                _client = new GameClient(new ClientOptions { AllowDirectIp = IPAddress.IsLoopback(endpoint.Address) });
                _pending.Clear();
                _sessionFinished = false;
                _player.ResetTo(Vector2.Zero);
                _dummy.ResetTo(new Vector2(3 * TilePixels, 0));
                _client.Connect(join.Address, join.Room, Encoding.UTF8.GetBytes(join.Ticket));
                _lastJoin = join;
            }
            _previousState = ClientState.Connecting;
            _hud.ShowConnection("正在连接服务端…", true, false);
        }
        catch (Exception error) when (error is IOException or ArgumentException or InvalidOperationException
            or BadImageFormatException or PlatformNotSupportedException or DllNotFoundException or EntryPointNotFoundException)
        {
            GD.PushWarning(error.Message);
            var message = error is FileNotFoundException or DllNotFoundException
                ? "找不到 astra_native.dll。请先构建服务端原生库。"
                : "无法连接。请检查地址、房间和本地服务端。";
            _hud.ShowConnection(message, false, CanResume());
        }
    }

    private void Leave()
    {
        _client?.Disconnect();
        _previousState = ClientState.Disconnected;
        _hud.ShowConnection("已离开房间。", false, CanResume());
    }

    private void HandleConnectionState()
    {
        var state = _client!.State;
        if (state == _previousState)
            return;
        _previousState = state;
        switch (state)
        {
            case ClientState.Joining:
                _hud.ShowConnection($"正在进入 {_lastJoin.Room}…", true, false);
                break;
            case ClientState.Active:
                _sessionFinished = false;
                _hud.ShowArena(_lastJoin.Room);
                break;
            case ClientState.Disconnected:
                _hud.ShowConnection("连接已断开。确认服务端正在运行后重试。", false, CanResume());
                break;
            case ClientState.Failed:
                _hud.ShowConnection(FailureMessage(_client.ServerFailure), false, CanResume());
                break;
        }
    }

    private bool CanResume() =>
        _client is not null && _client.ServerFailure != FailureCode.ResumeExpired &&
        _client.ServerFailure != FailureCode.RoomClosed && _client.CopyResumeToken().Length != 0;

    private static string FailureMessage(FailureCode? failure) => failure switch
    {
        FailureCode.Unauthorized => "入房票据无效。",
        FailureCode.RoomNotFound => "找不到这个房间。",
        FailureCode.RoomFull => "房间已满。",
        FailureCode.RoomClosed => "房间已关闭。",
        FailureCode.ResumeExpired => "原席位已过期，可以重新进入房间。",
        _ => "连接失败。请检查服务端是否已启动。",
    };

    private void UpdateFighters(Vector2 movement)
    {
        var client = _client!;
        if (!client.TryRenderLocal(out var local))
            return;
        _player.ApplyState(local, Project(local.X, local.Z), movement);
        _hud.UpdatePlayer(local.State);

        if (client.TryRenderRemote(DummyId, out var enemy))
            _dummy.ApplyState(enemy, Project(enemy.X, enemy.Z));
        var targetDefeated = false;
        foreach (var actor in client.LatestActors)
        {
            if (actor.Id == DummyId)
            {
                _hud.UpdateTarget(actor);
                targetDefeated = actor.Health <= 0;
                break;
            }
        }
        if (!_sessionFinished && (local.State.Health <= 0 || targetDefeated))
        {
            _sessionFinished = true;
            _hud.ShowOutcome(local.State.Health > 0 ? "演练胜利" : "演练结束");
        }

        var offset = (_dummy.Position - _player.Position) * 0.34f;
        _camera.Position = _player.Position + offset.LimitLength(118) - new Vector2(0, 20);
        _hud.UpdateLatency(client.RoundTripMilliseconds);
        _hud.SetMeleeEnabled(!_sessionFinished && local.State.Health > 0 &&
            local.State.AttackImpactTick == 0 && local.State.AttackReadyTick <= client.LatestTick);
        _hud.SetBuffEnabled(!_sessionFinished && local.State.Health > 0);
    }

    private void QueueAction(ArenaAction action)
    {
        if (_client is null || _sessionFinished || !_client.TryRenderLocal(out var local) || local.State.Health <= 0)
            return;
        if (action == ArenaAction.Melee && (local.State.AttackImpactTick != 0 || local.State.AttackReadyTick > _client.LatestTick))
            return;
        if (_client.TryQueueAction((uint)action, [], out var sequence))
            _pending.Add(sequence, action);
    }

    private void ApplyNotices()
    {
        foreach (var receipt in _client!.Results)
        {
            if (!_pending.Remove(receipt.Sequence, out var action))
                continue;
            if (receipt.Code == ResultCode.Applied && action == ArenaAction.AttackBuff)
            {
                _player.ShowBuff();
                _hud.ShowFeedback("增伤已施加");
            }
            else if (receipt.Code is ResultCode.Expired or ResultCode.Rejected)
            {
                _hud.ShowFeedback("动作未生效");
            }
        }

        foreach (var notice in _client.Events)
        {
            var source = Fighter(notice.Source);
            var target = Fighter(notice.Target);
            if (source is null || target is null)
                continue;
            switch ((ArenaEvent)notice.Kind)
            {
                case ArenaEvent.Windup:
                    source.WindupAt(target.Position);
                    break;
                case ArenaEvent.Hit:
                    source.StrikeAt(target.Position);
                    target.ShowDamage(notice.Value);
                    break;
                case ArenaEvent.Miss:
                    source.StrikeAt(target.Position);
                    break;
            }
        }
    }

    private ArenaFighter? Fighter(uint actor) => actor == _client!.ActorId ? _player : actor == DummyId ? _dummy : null;

    private static Vector2 Project(double x, double z) =>
        new((float)(x * TilePixels / 1000), (float)(z * TilePixels * GroundDepth / 1000));

    private static string FindNativeLibrary()
    {
        var configured = OS.GetEnvironment("ASTRA_NATIVE_DLL");
        var candidates = new[]
        {
            configured,
            ProjectSettings.GlobalizePath("res://native/astra_native.dll"),
            ProjectSettings.GlobalizePath("res://../../server/out/bridge/Release/astra_native.dll"),
            Path.Combine(Path.GetDirectoryName(OS.GetExecutablePath())!, "astra_native.dll"),
        };
        foreach (var path in candidates)
            if (File.Exists(path))
                return Path.GetFullPath(path);
        throw new FileNotFoundException("Build astra_native.dll or set ASTRA_NATIVE_DLL.");
    }

    private void ReadLaunchArguments()
    {
        var connect = false;
        foreach (var arg in OS.GetCmdlineUserArgs())
        {
            if (arg.StartsWith("--address=", StringComparison.Ordinal))
                _hud.Address = arg["--address=".Length..];
            if (arg == "--join")
                connect = true;
        }
        if (connect)
            Join();
    }

    private static void RegisterInput()
    {
        AddKeys("arena_left", Key.A, Key.Left);
        AddKeys("arena_right", Key.D, Key.Right);
        AddKeys("arena_up", Key.W, Key.Up);
        AddKeys("arena_down", Key.S, Key.Down);
        AddKeys("arena_attack", Key.Space, Key.J);
        AddKeys("arena_buff", Key.Q);
    }

    private static void AddKeys(string action, params Key[] keys)
    {
        if (InputMap.HasAction(action))
            return;
        InputMap.AddAction(action);
        foreach (var key in keys)
            InputMap.ActionAddEvent(action, new InputEventKey { PhysicalKeycode = key });
    }

    private readonly record struct JoinDetails(string Address, string Room, string Ticket);
}
