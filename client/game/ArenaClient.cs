using System.Buffers.Binary;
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
    private const string FirstPlaytestTicket = "local-player";
    private const string SecondPlaytestTicket = "local-player-2";
    private const int UdpIdentityMismatch = 2002;

    private enum ArenaAction : uint { Melee = 1, AttackBuff = 2, Restart = 3 }
    private enum ArenaEvent : uint { Windup = 1, Hit = 2, Miss = 3, Defeated = 4, DungeonCleared = 65, DungeonReturning = 66 }

    private ArenaHud _hud = null!;
    private BackendLobby _lobby = null!;
    private ArenaFighter _player = null!;
    private ArenaFighter _teammate = null!;
    private ArenaFighter _dummy = null!;
    private ArenaGround _ground = null!;
    private Camera2D _camera = null!;
    private GameClient? _client;
    private ArenaCombatTrace? _combatTrace;
    private BackendGrant? _managedGrant;
    private string _managedCharacterName = "";
    private bool _leaving;
    private bool _exiting;
    private bool _preparingUdp;
    private bool _preparedUdp;
    private DateTimeOffset _udpExpiresAt;
    private BackendNode? _preparedUdpHost;
    private string _joinedAuthorityGeneration = "";
    private JoinDetails _lastJoin;
    private string _activeTicket = "";
    private ClientState _previousState;
    private int _previousReconnectAttempt;
    private readonly Dictionary<ulong, ArenaAction> _pending = new();
    private ulong _pendingMelee;
    private ulong _meleeQueuedAtTick;
    private ulong _meleeAcceptedAtTick;
    private ulong _pendingBuff;
    private bool _sessionFinished;
    private bool _restartPending;
    private uint? _roundRevision;
    private ulong _roundSnapshotTick;
    private uint _teammateId;

    public override void _Ready()
    {
        _hud = GetNode<ArenaHud>("Interface/HUD");
        _lobby = GetNode<BackendLobby>("Interface/BackendLobby");
        _player = GetNode<ArenaFighter>("Fighters/Marin");
        _teammate = GetNode<ArenaFighter>("Fighters/Teammate");
        _dummy = GetNode<ArenaFighter>("Fighters/SparringDummy");
        _ground = GetNode<ArenaGround>("Ground");
        _camera = GetNode<Camera2D>("Camera");
        _hud.ConnectRequested += Join;
        _hud.LobbyRequested += () => _lobby.Open();
        _hud.CommunityRequested += () =>
        {
            if (_managedGrant is { } grant && _client?.State == ClientState.Active)
                _lobby.OpenCommunityInRoom(grant);
        };
        _lobby.RoomRequested += JoinManaged;
        _lobby.GameSessionEnded += ReturnToLobby;
        _hud.LeaveRequested += Leave;
        _hud.AttackRequested += () => QueueAction(ArenaAction.Melee);
        _hud.BuffRequested += () => QueueAction(ArenaAction.AttackBuff);
        _hud.RestartRequested += RequestRestart;
        _hud.InteractionRequested += Interact;
        _hud.FarmPlotRequested += TendFarm;
        _hud.PlaceFurnitureRequested += ToggleFurniturePlacement;
        _hud.ReclaimFurnitureRequested += ReclaimNearbyFurniture;
        InitializeExpeditionBow();
        InitializeDungeonRewards();
        RegisterInput();
        ReadLaunchArguments();
    }

    public override void _ExitTree()
    {
        _exiting = true;
        _personalWorldRecovery?.Cancel();
        _worldObjectView?.Dispose();
        _farmState?.Dispose();
        _client?.Dispose();
        ClearManagedUdp();
        _combatTrace?.Flush();
    }

    public override void _Process(double delta)
    {
        if (_client is null)
            return;

        var gameInput = !_lobby.Visible && !_traversing && !IsFarm && !_showingArrival;
        if (_spatialView is { } spatial)
        {
            UpdateSpatialRoom(spatial, gameInput, delta);
            return;
        }
        var movement = gameInput && !_sessionFinished && _client.TryRenderLocal(out var previous) && previous.State.Health > 0
            ? Input.GetVector("arena_left", "arena_right", "arena_up", "arena_down")
            : Vector2.Zero;
        _client.Update(new MoveDirection(Math.Sign(movement.X), Math.Sign(movement.Y)));
        HandleConnectionState();
        if (_client is not { State: ClientState.Active })
        {
            ResetLocalMelee();
            ClearBowPresentation();
            return;
        }

        if (IsFarm)
        {
            UpdateFarm();
            return;
        }

        UpdateFighters(movement);
        if (InDungeon && _client.TryAuthoritativeActor(_client.ActorId, out _))
            _client.TryReportSceneReady();
        UpdateWorldArrival(delta);
        ApplyNotices();
        UpdateExpeditionBow(_client, movement, delta);
        AdvanceLocalCombat(_client, delta);
        if (gameInput && IsExpedition && _managedGrant?.Map?.ForbidCharacterSwitch != true)
        {
            for (var slot = 1; slot <= 3; ++slot)
            {
                if (Input.IsActionJustPressed($"formation_{slot}"))
                    _client.TrySwitchCharacter(slot, out _);
            }
        }
        if (gameInput && Input.IsActionJustPressed("arena_attack"))
            QueueAction(ArenaAction.Melee, "keyboard");
        if (gameInput && Input.IsActionJustPressed("arena_buff"))
            QueueAction(ArenaAction.AttackBuff);
        if (gameInput && Input.IsActionJustPressed("expedition_bow"))
            QueueExpeditionProjectile(OrdinaryBowAction, aimAtMouse: true);
        if (gameInput && Input.IsActionJustPressed("expedition_charged_bow"))
            QueueExpeditionProjectile(ChargedBowAction, aimAtMouse: true);
        if (gameInput && Input.IsActionJustPressed("arena_restart"))
            RequestRestart();
        UpdateExplorationInteraction(delta);
        if (gameInput && Input.IsActionJustPressed("arena_interact"))
            Interact();

        _hud.TickFeedback(delta);
    }

    private async void Join()
    {
        if (_preparingUdp || _leaving || _personalWorldRecovery is not null || _client?.IsReconnecting == true ||
            _client?.State is ClientState.Connecting or ClientState.Joining or ClientState.Active)
            return;

        if (_managedGrant is { } grant)
        {
            if (_pendingPassage is { } passage && ReferenceEquals(passage.Grant, grant))
            {
                Interact();
                return;
            }
            if ((ReferenceEquals(grant, _personalWorldRecoveryAttempted) || _personalWorldArrival is not null) &&
                TryRecoverPersonalWorld())
                return;
            if (CanResume())
            {
                if (string.IsNullOrEmpty(grant.AuthorityGeneration) && !grant.Room.Node.DirectIp && _udpExpiresAt <= DateTimeOffset.UtcNow.AddMinutes(1) &&
                    !await PrepareManagedUdpAsync(grant.Room.Node, fresh: false))
                    return;
                StartConnection(_lastJoin, resume: true, _lastJoin.Ticket);
            }
            else if (_client is null || !MayRecoverAfterLoss(_client) || !TryRecoverPersonalWorld())
                Leave();
            return;
        }

        var address = _hud.Address.Trim();
        var room = _hud.Room.Trim();
        var ticket = _hud.Ticket;
        if (!IPEndPoint.TryParse(address, out var endpoint) || endpoint.Port == 0 || room.Length == 0)
        {
            _hud.ShowConnection("填入带端口的 IP 地址和房间名。", false, false);
            return;
        }

        var join = new JoinDetails(endpoint.ToString(), room, ticket, IsPlaytestAddress(endpoint.Address));
        if (join.AutomaticSeat && (!join.AllowDirectIp || join.Room != "arena"))
        {
            _hud.ShowConnection("请填写这个房间的入房票据。", false, false);
            return;
        }
        StartConnection(join, resume: join == _lastJoin && CanResume(),
            ticket: join.AutomaticSeat ? FirstPlaytestTicket : join.Ticket);
    }

    private async void JoinManaged(BackendGrant grant, string character) => await JoinManagedAsync(grant, character);

    private async Task<bool> JoinManagedAsync(BackendGrant grant, string character, CancellationToken stop = default)
    {
        try
        {
            var resumeToken = grant.GetResumeTokenBytes();
            var ticket = resumeToken.Length == 0 ? grant.GetTicketBytes() : [];
            _lobby.PausePoseReportUploads();
            var restoringWorld = _personalWorldRecovery is not null;
            if (!restoringWorld)
                ShowManagedGrant(grant, character);
            var node = grant.Room.Node;
            var join = new JoinDetails(node.Udp, grant.Room.Id, grant.Ticket, node.DirectIp, node.UdpIdentity);
            if (!node.DirectIp && !await PrepareManagedUdpAsync(node, fresh: true, stop))
                return false;
            if (_exiting || _leaving || stop.IsCancellationRequested)
                return false;
            var previous = _managedGrant;
            if (restoringWorld)
                ShowManagedGrant(grant, character);
            if (StartConnection(join, resume: false, grant.Ticket, ticket, resumeToken))
            {
                if (resumeToken.Length == 0 && _lobby.ShouldPlayArrival(grant))
                    BeginWorldArrival();
                return true;
            }
            if (restoringWorld)
                _managedGrant = previous;
            return false;
        }
        catch (FormatException)
        {
            if (!_exiting && !stop.IsCancellationRequested)
                _lobby.Open(message: "服务器返回的入房票据无效。");
            return false;
        }
    }

    private void ShowManagedGrant(BackendGrant grant, string character)
    {
        ResetWorldArrival();
        _managedGrant = grant;
        _managedCharacterName = character;
        _hud.SetManagedConnection(true, character);
    }

    private async Task<bool> PrepareManagedUdpAsync(BackendNode host, bool fresh, CancellationToken stop = default)
    {
        _preparingUdp = true;
        _hud.ShowConnection("正在验证 UDP 宿主…", true, false);
        try
        {
            if (fresh)
            {
                GameClient.LoadNativeLibrary(FindNativeLibrary());
                _client?.Dispose();
                _client = null;
                GameClient.ResetUdpCredentials();
                _preparedUdp = true;
            }
            _udpExpiresAt = await _lobby.PrepareUdpAsync(host, stop);
            if (stop.IsCancellationRequested)
                return false;
            _preparedUdpHost = host;
            return !_exiting;
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error) || IsNativeConnectionError(error))
        {
            if (!_exiting && !stop.IsCancellationRequested)
                _hud.ShowConnection("无法取得有效的 UDP 证书。请检查账号服务和宿主配置。", false, CanResume());
            return false;
        }
        finally { _preparingUdp = false; }
    }

    private void ClearManagedUdp()
    {
        if (_preparedUdp)
        {
            GameClient.ResetUdpCredentials();
            _preparedUdp = false;
            _udpExpiresAt = default;
            _preparedUdpHost = null;
        }
    }

    private async Task PrepareReconnectAsync(CancellationToken stop)
    {
        if (_managedGrant is not { Room.Node: { DirectIp: false } host } ||
            _udpExpiresAt > DateTimeOffset.UtcNow.AddMinutes(1))
            return;
        var expires = await _lobby.PrepareUdpAsync(host, stop);
        stop.ThrowIfCancellationRequested();
        _udpExpiresAt = expires;
    }

    private async Task<RoomReconnectTarget?> ResolveManagedReconnectAsync(CancellationToken stop)
    {
        var grant = _managedGrant ?? throw new InvalidOperationException("The room grant is unavailable.");
        try
        {
            var location = await _lobby.LocateRoomSeatAsync(grant, stop);
            if (location is null)
                return null;
            var host = location.Node;
            if (host.DirectIp != grant.Room.Node.DirectIp)
                throw new IOException("The new room host changed its UDP authentication mode.");
            if (!host.DirectIp && (_preparedUdpHost != host || _udpExpiresAt <= DateTimeOffset.UtcNow.AddMinutes(1)))
            {
                var expires = await _lobby.PrepareUdpAsync(host, stop);
                stop.ThrowIfCancellationRequested();
                _udpExpiresAt = expires;
                _preparedUdpHost = host;
            }
            return new(host.Udp, host.DirectIp, host.UdpIdentity, location.AuthorityGeneration);
        }
        catch (BackendException error) when ((int)error.Status is 429 or 502 or 503 or 504) { return null; }
        catch (HttpRequestException) { return null; }
    }

    private static bool IsNativeConnectionError(Exception error) => error is IOException or ArgumentException
        or InvalidOperationException or BadImageFormatException or PlatformNotSupportedException or DllNotFoundException
        or EntryPointNotFoundException;

    private bool StartConnection(JoinDetails join, bool resume, string ticket, byte[]? ticketBytes = null, byte[]? resumeToken = null)
    {
        _lobby.PausePoseReportUploads();
        try
        {
            GameClient.LoadNativeLibrary(FindNativeLibrary());
            if (resume)
            {
                _client!.Reconnect();
            }
            else
            {
                _client?.Dispose();
                var generation = _managedGrant?.AuthorityGeneration;
                var clustered = !string.IsNullOrEmpty(generation);
                _client = new GameClient(new ClientOptions
                {
                    AllowDirectIp = join.AllowDirectIp,
                    ExpectedUdpHost = join.ExpectedUdpHost,
                    MapCollision = _lobby.CreateMapCollision(_managedGrant?.Map),
                    Reconnect = clustered ? new ReconnectPolicy { MaxDuration = TimeSpan.FromSeconds(35), MaxAttempts = 8 } : new ReconnectPolicy(),
                }, movement: _managedGrant?.Map?.Spatial is null ? null : static (state, _) => state.Position,
                    prepareReconnect: clustered ? null : PrepareReconnectAsync,
                    resolveReconnect: clustered ? ResolveManagedReconnectAsync : null);
                if (_client.MapCollision is { } collision)
                    collision.VisibleBlockersChanged += _ground.SetCollision;
                _client.PredictedEffectChanged += OnMeleePrediction;
                if (_combatTrace is { } trace)
                {
                    var client = _client;
                    client.ActionTraced += point => trace.RecordSdk(point, client);
                }
                _pending.Clear();
                ResetLocalMelee();
                _sessionFinished = false;
                _restartPending = false;
                _roundRevision = null;
                _roundSnapshotTick = 0;
                _player.ResetTo(Vector2.Zero);
                _teammateId = 0;
                _teammate.Hide();
                _dummy.ResetTo(new Vector2(3 * TilePixels, 0));
                ResetExpedition();
                ResetFarm();
                _joinedAuthorityGeneration = generation ?? "";
                _client.Connect(join.Address, join.Room, ticketBytes ?? Encoding.UTF8.GetBytes(ticket), resumeToken, _joinedAuthorityGeneration);
                ResetSpatialView(_managedGrant?.Map);
                _lastJoin = join;
                _activeTicket = ticket;
                GetWindow().Title = _managedGrant is not null ? "Astra Wanderer · 在线" :
                    ticket == SecondPlaytestTicket ? "Astra Wanderer · 玩家 2" : "Astra Wanderer · 玩家 1";
            }
            _previousState = ClientState.Connecting;
            _previousReconnectAttempt = 0;
            _hud.ShowConnection("正在连接服务端…", true, false);
            return true;
        }
        catch (Exception error) when (IsNativeConnectionError(error))
        {
            GD.PushWarning(error.Message);
            var message = error is FileNotFoundException or DllNotFoundException
                ? "找不到 astra_native.dll。请先构建服务端原生库。"
                : "无法连接。请检查地址、房间和本地服务端。";
            _hud.ShowConnection(message, false, CanResume());
            return false;
        }
    }

    private void Leave()
    {
        if (_client?.State == ClientState.Active && _managedGrant is { } grant && _lobby.IsDungeon(grant))
            _ = ReturnFromDungeonAsync(grant);
        else
            Leave("已离开房间。");
    }

    private async Task ReturnFromDungeonAsync(BackendGrant grant)
    {
        if (_leaving || _preparingUdp || _traversing)
            return;
        _traversing = true;
        _hud.ShowConnection("正在返回世界…", true, false);
        try
        {
            BackendGrant destination;
            for (var attempt = 0; ; attempt++)
            {
                try
                {
                    destination = await _lobby.ExitDungeonAsync(grant);
                    break;
                }
                catch (BackendException error) when (!_exiting && error.Code == "dungeon_return_pending" && attempt < 60)
                {
                    await Task.Delay(500);
                }
                catch (BackendException error) when (!_exiting && error.Status == HttpStatusCode.NotFound)
                {
                    destination = await _lobby.ContinueSavedWorldAsync(CancellationToken.None);
                    break;
                }
                catch (Exception error) when (!_exiting && RetryPassage(error) && attempt == 0)
                {
                    await Task.Delay(250);
                }
                if (_exiting)
                    return;
            }
            if (!_exiting)
                await JoinManagedAsync(destination, _managedCharacterName);
        }
        catch (Exception error) when (BackendLobby.IsBackendError(error))
        {
            if (!_exiting)
                _hud.ShowConnection(BackendLobby.Describe(error), true, false);
        }
        finally { _traversing = false; }
    }

    private async void Leave(string successNotice)
    {
        var restoringWorld = _personalWorldRecovery is not null;
        var reconnecting = _client?.IsReconnecting == true || restoringWorld;
        if (_leaving || _preparingUdp && !restoringWorld || _traversing || _farmBusy && !reconnecting)
            return;
        _personalWorldRecovery?.Cancel();
        _client?.Disconnect();
        ResetWorldArrival();
        ResetLocalMelee();
        _previousState = ClientState.Disconnected;
        if (_managedGrant is { } grant)
        {
            _leaving = true;
            _hud.ShowConnection("正在离开房间…", true, false);
            var notice = successNotice;
            try
            {
                await _lobby.ReleaseAsync(grant);
            }
            catch (BackendException error) when (error.Status is HttpStatusCode.NotFound or HttpStatusCode.Gone) { }
            catch (Exception error) when (BackendLobby.IsBackendError(error))
            {
                notice = "未能确认离房。席位会在重连窗口后释放。";
            }
            if (_exiting)
                return;
            ClearManagedRoom();
            _leaving = false;
            _hud.ShowConnection(notice, false, false);
            _lobby.ResumePoseReportUploads();
            _lobby.Open(message: notice);
            return;
        }
        _lobby.ResumePoseReportUploads();
        _hud.ShowConnection(reconnecting ? "已取消自动重连。" : "已离开房间。", false, CanResume());
    }

    private void HandleConnectionState()
    {
        var client = _client!;
        var state = client.State;
        var attempt = client.IsReconnecting ? client.ReconnectAttempts : 0;
        if (state == _previousState && attempt == _previousReconnectAttempt)
            return;
        _previousState = state;
        _previousReconnectAttempt = attempt;
        if (client.IsReconnecting)
        {
            var message = attempt == 0 ? "连接中断，正在恢复原席位…" : $"正在恢复原席位（第 {attempt} 次）…";
            _hud.ShowConnection(message, true, false, reconnecting: true);
            return;
        }

        switch (state)
        {
            case ClientState.Joining:
                _hud.ShowConnection($"正在进入 {_lastJoin.Room}…", true, false);
                break;
            case ClientState.Active:
                var authority = client.TraceRoom.AuthorityGeneration;
                var resumedOnNewAuthority = authority.Length != 0 && authority != _joinedAuthorityGeneration;
                _joinedAuthorityGeneration = authority;
                _personalWorldReached = _managedGrant is { Room: { Personal: true, WorldId.Length: > 0 }, Map: not null } ? _managedGrant : null;
                _sessionFinished = false;
                _restartPending = false;
                if (IsFarm)
                {
                    _farmActivity = null;
                    _farmDirty = true;
                    _hud.ShowFarm(_managedGrant!.Room.Name);
                }
                else if (_spatialView is not null)
                    _hud.ShowSpatial(_managedGrant?.Room.Name ?? _lastJoin.Room);
                else
                    _hud.ShowArena(_managedGrant?.Room.Name ?? _lastJoin.Room, IsExpedition);
                if (_personalWorldArrival is { } arrival && ReferenceEquals(arrival.Grant, _managedGrant))
                {
                    _personalWorldArrival = null;
                    _hud.ShowFeedback(arrival.Notice);
                }
                else if (_personalWorldReached is not null && resumedOnNewAuthority)
                    _hud.ShowFeedback("已接回原席位，可以继续当前探索。");
                break;
            case ClientState.Disconnected:
                if (_traversing)
                    break;
                if (InDungeon && client.AuthorityClosedLink && _managedGrant is { } finishedDungeon)
                {
                    _ = ReturnFromDungeonAsync(finishedDungeon);
                    break;
                }
                if (MayRecoverAfterLoss(client) && TryRecoverPersonalWorld(automatic: true))
                    break;
                if (_personalWorldRecovery is not null)
                    break;
                if (_personalWorldArrival is not null && !ReferenceEquals(_personalWorldRecoveryBlocked, _personalWorldReached))
                {
                    _hud.ShowConnection("连接新宿主中断。可以重试进入原世界。", false, true);
                    break;
                }
                _hud.ShowConnection(client.TransportReason == UdpIdentityMismatch ? "UDP 宿主身份与入房信息不一致。" :
                    "连接已断开。确认服务端正在运行后重试。", false, CanResume());
                break;
            case ClientState.Failed:
                if (client.ServerFailure == FailureCode.SessionReplaced)
                {
                    _lobby.EndGameSession("游戏已由另一台设备接管。");
                    break;
                }
                if (InDungeon && _managedGrant is { } dungeon &&
                    client.ServerFailure is FailureCode.RoomClosed or FailureCode.RoomNotFound or FailureCode.ResumeExpired)
                {
                    _ = ReturnFromDungeonAsync(dungeon);
                    break;
                }
                if (_managedGrant?.ResumeToken is not null &&
                    client.ServerFailure is FailureCode.ResumeExpired or FailureCode.RoomNotFound)
                {
                    const string expired = "原席位已结束，可从存档继续。";
                    ReturnToLobby(expired);
                    _lobby.Open(message: expired);
                    break;
                }
                if (client.ServerFailure == FailureCode.VisitOwnerOffline &&
                    TryRecoverPersonalWorld(automatic: true, ownerOffline: true))
                    break;
                if (_personalWorldRecovery is not null || MayRecoverAfterLoss(client) && TryRecoverPersonalWorld(automatic: true))
                    break;
                if (_personalWorldArrival is not null && !ReferenceEquals(_personalWorldRecoveryBlocked, _personalWorldReached))
                {
                    _hud.ShowConnection(FailureMessage(client.ServerFailure), false, true);
                    break;
                }
                if (client.ActorId == 0 && _lastJoin.AutomaticSeat && _activeTicket == FirstPlaytestTicket &&
                    client.ServerFailure is FailureCode.IdentityInUse or FailureCode.Unauthorized)
                {
                    StartConnection(_lastJoin, resume: false, ticket: SecondPlaytestTicket);
                    return;
                }
                var failure = client.TransportReason == UdpIdentityMismatch ? "UDP 宿主身份与入房信息不一致。" :
                    client.ReconnectAttempts > 0 && client.ServerFailure is null ? "自动重连未能恢复房间，请检查网络后重试。" :
                    FailureMessage(client.ServerFailure);
                _hud.ShowConnection(failure, false, CanResume());
                break;
        }
    }

    private void ClearManagedRoom()
    {
        _managedGrant = null;
        _personalWorldReached = _personalWorldRecoveryAttempted = _personalWorldRecoveryBlocked = null;
        _personalWorldArrival = null;
        _client?.Dispose();
        _client = null;
        ClearManagedUdp();
        ResetExpedition();
        ResetFarm();
        ResetSpatialView(null);
        _hud.SetManagedConnection(false);
    }

    private void ReturnToLobby(string notice)
    {
        _personalWorldRecovery?.Cancel();
        ResetWorldArrival();
        ResetLocalMelee();
        ClearManagedRoom();
        _hud.ShowConnection(notice, false, false);
    }

    private bool CanResume() => _client?.CanResume == true;

    private string FailureMessage(FailureCode? failure) => failure switch
    {
        FailureCode.Unauthorized => "入房票据无效。",
        FailureCode.IdentityInUse when _lastJoin.AutomaticSeat => "没有空闲的试玩席位。",
        FailureCode.IdentityInUse => "该玩家席位已被占用，可清空票据自动选席。",
        FailureCode.RoomNotFound => "找不到这个房间。",
        FailureCode.RoomFull => "房间已满。",
        FailureCode.RecordViewLimit => "当前席位可见的数据超过同步上限，请联系房间管理员。",
        FailureCode.RoomClosed => "房间已关闭。",
        FailureCode.RoomFailed => "房间运行异常，已停止连接。",
        FailureCode.RoomAuthorityLost => "原宿主已失去房间权威。",
        FailureCode.VisitOwnerOffline => "世界主人已下线。",
        FailureCode.ResumeExpired => "原席位已过期，可以重新进入房间。",
        _ => "连接失败。请检查服务端是否已启动。",
    };

    private uint _renderedLocalActor;

    private void UpdateFighters(Vector2 movement)
    {
        var client = _client!;
        if (!client.TryRenderLocal(out var local))
            return;

        var switched = _renderedLocalActor != 0 && _renderedLocalActor != local.State.Id;
        var roundChanged = !switched && _roundRevision is uint previous && previous != local.State.MotionRevision;
        _renderedLocalActor = local.State.Id;
        _roundRevision = local.State.MotionRevision;
        var playerPosition = Project(local.X, local.Z);
        if (roundChanged || switched)
        {
            if (roundChanged)
                _roundSnapshotTick = client.LatestTick;
            _restartPending = false;
            _pending.Clear();
            ClearBowPresentation();
            _localProjectileSkills.Clear();
            ResetLocalMelee();
            _hud.ClearFeedback();
            _player.ResetTo(playerPosition);
        }
        _player.ApplyState(local, playerPosition, client.PredictedTick, movement);
        _hud.UpdatePlayer(local.State);
        if (IsExpedition)
        {
            UpdateExpedition(client, local, roundChanged || switched);
            return;
        }

        var targetDefeated = false;
        ActorState? teammate = null;
        foreach (var actor in client.LatestActors)
        {
            if (actor.Id == DummyId)
            {
                ApplyRemote(_dummy, actor, roundChanged);
                _hud.UpdateTarget(actor);
                targetDefeated = actor.Health <= 0;
            }
            else if (actor.Id != client.ActorId)
            {
                teammate = actor;
            }
        }
        UpdateTeammate(teammate, roundChanged);
        var teammateAlive = teammate is { Health: > 0 };
        _sessionFinished = targetDefeated || local.State.Health <= 0 && !teammateAlive;
        if (_sessionFinished)
            _player.ClearPredictedWindup();
        var outcome = targetDefeated ? "演练胜利" :
            _sessionFinished ? "演练结束" : local.State.Health <= 0 ? "已倒下 · 观战" : null;
        _hud.UpdateOutcome(outcome, _sessionFinished, _restartPending);

        var focus = local.State.Health <= 0 && teammateAlive && _teammate.Visible ? _teammate.Position : _player.Position;
        var offset = (_dummy.Position - focus) * 0.34f;
        _camera.Position = focus + offset.LimitLength(118) - new Vector2(0, 20);
        if (roundChanged)
            _camera.ResetSmoothing();
        _hud.UpdateRoomStatus(client.RoundTripMilliseconds, teammate.HasValue ? 2 : 1);
        _hud.SetMeleeEnabled(!_sessionFinished && CanQueueMelee(client, local.State));
        _hud.SetBuffEnabled(!_sessionFinished && local.State.Health > 0 && _pendingBuff == 0);
    }

    private void UpdateTeammate(ActorState? teammate, bool roundChanged)
    {
        if (teammate is not { } actor)
        {
            _teammateId = 0;
            _teammate.Hide();
            return;
        }
        ApplyRemote(_teammate, actor, roundChanged || _teammateId != actor.Id);
        _teammateId = actor.Id;
        _teammate.Show();
    }

    private void ApplyRemote(ArenaFighter fighter, ActorState state, bool reset)
    {
        var client = _client!;
        var useDelayed = client.TryRenderRemote(state.Id, out var delayed) && delayed.State.MotionRevision == state.MotionRevision;
        var pose = useDelayed ? delayed : new RenderActor(state, state.Position.X, state.Position.Z);
        var position = Project(pose.X, pose.Z);
        if (reset)
            fighter.ResetTo(position);
        fighter.ApplyState(pose, position, useDelayed ? (ulong)client.RemoteRenderTick : client.LatestTick);
    }

    private void QueueAction(ArenaAction action, string source = "hud")
    {
        if (_spatialView is { } spatial)
        {
            if (action == ArenaAction.Melee && !_lobby.Visible && _client is { State: ClientState.Active } client)
                spatial.Attack(client);
            return;
        }
        ArenaCombatTrace.Stamp? pressed = action == ArenaAction.Melee && _combatTrace is not null
            ? ArenaCombatTrace.Now() : null;
        if (_client is null || _lobby.Visible || _traversing || _sessionFinished || _showingArrival ||
            !_client.TryRenderLocal(out var local) || local.State.Health <= 0)
            return;
        if (action == ArenaAction.Melee && !CanQueueMelee(_client, local.State))
            return;
        if (action == ArenaAction.AttackBuff && _pendingBuff != 0)
            return;
        TryQueueRoundAction(action, pressed, source);
    }

    private void RequestRestart()
    {
        if (InDungeon)
        {
            if (_dungeonRun?.Phase == "failed" && _managedGrant is { } dungeon)
                _ = ReturnFromDungeonAsync(dungeon);
            return;
        }
        if (_sessionFinished && !_restartPending && !_lobby.Visible && !_traversing &&
            _managedGrant is { Room.Personal: true, Map.Spatial: null } grant)
        {
            ReviveCampaign(grant);
            return;
        }
        if (_sessionFinished && !_restartPending && !_lobby.Visible && !_traversing && TryQueueRoundAction(ArenaAction.Restart))
        {
            _restartPending = true;
            _player.SetRespawnPending(IsExpedition);
            _hud.UpdateOutcome(IsExpedition ? "正在返回营地…" : "正在重开…", true, true);
        }
    }

    private (BackendGrant Grant, string Request)? _pendingRevival;

    private async void ReviveCampaign(BackendGrant grant)
    {
        if (_pendingRevival is not { } request || !ReferenceEquals(request.Grant, grant))
            _pendingRevival = request = (grant, Guid.NewGuid().ToString("N"));
        _restartPending = true;
        try
        {
            var newGrant = await _lobby.ReviveAsync(grant, request.Request);
            _pendingRevival = null;
            if (newGrant is not null && !_exiting && ReferenceEquals(grant, _managedGrant))
                await JoinManagedAsync(newGrant, _managedCharacterName);
        }
        catch (BackendException error)
        {
            if (!RetryPassage(error))
                _pendingRevival = null;
            _hud.ShowFeedback(error.Code == "roster_still_alive" ? "正在切换到存活角色" : "复活请求未完成，请重试");
        }
        catch (HttpRequestException)
        {
            _hud.ShowFeedback("无法联系服务器，请重试");
        }
        finally
        {
            _restartPending = false;
        }
    }

    private bool TryQueueRoundAction(ArenaAction action, ArenaCombatTrace.Stamp? pressed = null, string? inputSource = null)
    {
        if (_client is null || _roundRevision is not uint revision)
            return false;
        var target = action == ArenaAction.Melee && IsExpedition ? _expeditionTarget : 0;
        if (action == ArenaAction.Melee && IsExpedition && target == 0)
            return false;
        Span<byte> payload = stackalloc byte[target != 0 ? 8 : 4];
        BinaryPrimitives.WriteUInt32LittleEndian(payload, revision);
        if (target != 0)
            BinaryPrimitives.WriteUInt32LittleEndian(payload[4..], target);
        if (!_client.TryQueuePredictedAction((uint)action, payload, out var sequence, target))
            return false;
        _pending.Add(sequence, action);
        if (action == ArenaAction.AttackBuff)
        {
            _pendingBuff = sequence;
            _player.PreviewAttackBuff(sequence);
            _hud.SetBuffEnabled(false);
        }
        if (action == ArenaAction.Melee)
        {
            if (_combatTrace is { } inputTrace && pressed is { } input)
                inputTrace.Record(new(_client.TraceRoom, _client.SeatActorId, sequence), "input", input, _client.LatestTick, source: inputSource);
            _pendingMelee = sequence;
            _meleeQueuedAtTick = _client.LatestTick;
            _hud.SetMeleeEnabled(false);
            if (_client.TryRenderLocal(out var actor))
                QueueLocalMeleePresentation(_client, actor.State, sequence, target != 0 ? target : DummyId);
        }
        return true;
    }

    private bool CanQueueMelee(GameClient client, ActorState local) =>
        _pendingMelee == 0 && _meleeAcceptedAtTick <= client.LatestTick && local.Health > 0 &&
        CanSendBufferedAction(client, MeleeReadyTick(local));

    private void ResetLocalMelee()
    {
        _pendingMelee = _meleeQueuedAtTick = _meleeAcceptedAtTick = 0;
        _queuedMeleePresentation = null;
        _pendingBuff = 0;
        ClearLocalMelee(cancel: true);
        _player.ClearBuffPreview();
        _player.SetRespawnPending(false);
    }

    private void OnMeleePrediction(EffectPrediction change)
    {
        if (_localMelee?.Sequence == change.Origin.Sequence && change.Origin.Stream == PredictionStream.Action && change.Origin.Ordinal == 0 &&
            change.Status is PredictionOutputStatus.Rejected or PredictionOutputStatus.Expired or
                PredictionOutputStatus.Removed)
            ClearLocalMelee(cancel: true);
    }

    internal bool HasCombatTraceStage(string stage) => _combatTrace?.HasStage(stage) == true;

    private void ApplyNotices()
    {
        foreach (var receipt in _client!.Results)
        {
            if (!_pending.Remove(receipt.Sequence, out var action))
                continue;
            if (ApplyProjectileReceipt(receipt, _client, (uint)action))
                continue;
            if (action == ArenaAction.Melee && _pendingMelee == receipt.Sequence)
            {
                _pendingMelee = 0;
                if (_queuedMeleePresentation?.Sequence == receipt.Sequence)
                    _queuedMeleePresentation = null;
                if (receipt.Code == ResultCode.Applied)
                {
                    _meleeAcceptedAtTick = receipt.Tick;
                    ConfirmLocalMelee(receipt.Sequence, receipt.Tick);
                }
            }
            if (action == ArenaAction.Restart)
            {
                if (receipt.Code != ResultCode.Applied)
                {
                    _restartPending = false;
                    _player.SetRespawnPending(false);
                }
                continue;
            }
            if (action == ArenaAction.AttackBuff && _pendingBuff == receipt.Sequence)
            {
                _pendingBuff = 0;
                _player.ResolveAttackBuff(receipt.Sequence, receipt.Tick, receipt.Code == ResultCode.Applied);
                if (receipt.Code == ResultCode.Applied)
                    _hud.ShowFeedback("增伤已施加");
            }
            if (receipt.Code is ResultCode.Expired or ResultCode.Rejected)
            {
                _hud.ShowFeedback("动作未生效");
            }
        }

        foreach (var notice in _client.Events)
        {
            if (notice.Kind == (uint)ArenaEvent.Defeated && notice.Tick >= _roundSnapshotTick)
                ObserveDefeatedGuard(notice);
            if (notice.Kind == (uint)ArenaEvent.DungeonCleared && notice.Tick >= _roundSnapshotTick)
            {
                _hud.ShowFeedback("挑战完成");
                _explorationPollDue = 0;
            }
            if (notice.Kind == (uint)ArenaEvent.DungeonReturning && InDungeon && _managedGrant is { } dungeon)
                _ = ReturnFromDungeonAsync(dungeon);
            if (notice.Kind == (uint)ArenaEvent.Windup && notice.Tick >= _roundSnapshotTick &&
                notice.Origin is { Stream: PredictionStream.Action, Ordinal: 0 } origin &&
                (origin.ActorId == notice.Source || origin.ActorId == _client.SeatActorId))
            {
                if (notice.Source == _client.ActorId)
                    ConfirmLocalMelee(origin.Sequence, notice.Tick, Fighter(notice.Target)?.Position);
                if (_combatTrace is { } trace)
                    trace.Record(new(_client.TraceRoom, origin.ActorId, origin.Sequence), "windup_authority_received",
                        ArenaCombatTrace.Now(), notice.Tick, target: notice.Target);
            }
        }

        foreach (var notice in _client.PresentationEvents)
        {
            if (notice.Tick < _roundSnapshotTick)
                continue;
            if (notice.Source == _client.ActorId &&
                (notice.Kind is (uint)ArenaEvent.Hit or (uint)ArenaEvent.Miss) && ResolveLocalMelee(notice))
                continue;
            var source = Fighter(notice.Source);
            var target = Fighter(notice.Target);
            if (source is null || target is null)
                continue;
            // A delayed result from a prior attack may still hurt its target,
            // but must not replace the controlled player's newer startup.
            var canAnimate = notice.Source != _client.ActorId || notice.Tick > _meleeQueuedAtTick;
            switch ((ArenaEvent)notice.Kind)
            {
                case ArenaEvent.Windup:
                    if (canAnimate)
                    {
                        source.WindupAt(target.Position);
                        if (_combatTrace is { } trace && notice.Origin is { Stream: PredictionStream.Action, Ordinal: 0 } origin &&
                            (origin.ActorId == notice.Source || origin.ActorId == _client.SeatActorId))
                            trace.TrackDraw(source, new(_client.TraceRoom, origin.ActorId, origin.Sequence), notice.Tick, notice.Target);
                    }
                    break;
                case ArenaEvent.Hit:
                    if (canAnimate)
                        source.StrikeAt(target.Position);
                    target.ShowDamage(notice.Value);
                    break;
                case ArenaEvent.Miss:
                    if (canAnimate)
                        source.StrikeAt(target.Position);
                    break;
            }
        }
    }

    private ArenaFighter? Fighter(uint actor)
    {
        if (actor == _client!.ActorId)
            return _player;
        if (IsExpedition)
            return _expeditionFighters.GetValueOrDefault(actor);
        return actor == DummyId ? _dummy : actor == _teammateId && _teammate.Visible ? _teammate : null;
    }

    private static bool IsPlaytestAddress(IPAddress address)
    {
        if (IPAddress.IsLoopback(address))
            return true;
        if (address.IsIPv4MappedToIPv6)
            address = address.MapToIPv4();
        var bytes = address.GetAddressBytes();
        return bytes.Length == 4 && (bytes[0] == 10 || bytes[0] == 172 && bytes[1] is >= 16 and <= 31 ||
            bytes[0] == 192 && bytes[1] == 168);
    }

    internal static Vector2 Project(double x, double z) =>
        new((float)(x * TilePixels / 1000), (float)(z * TilePixels * GroundDepth / 1000));

    private static string FindNativeLibrary()
    {
        if (ClientPackage.NativeLibraryPath() is { } packaged)
            return packaged;
        var configured = OS.GetEnvironment("ASTRA_NATIVE_DLL");
        var candidates = new[]
        {
            configured,
            Path.Combine(Path.GetDirectoryName(OS.GetExecutablePath())!, "astra_native.dll"),
            ProjectSettings.GlobalizePath("res://native/astra_native.dll"),
            ProjectSettings.GlobalizePath("res://../../server/out/bridge/Release/astra_native.dll"),
        };
        foreach (var path in candidates)
            if (File.Exists(path))
                return Path.GetFullPath(path);
        throw new FileNotFoundException("Build astra_native.dll or set ASTRA_NATIVE_DLL.");
    }

    private void ReadLaunchArguments()
    {
        if (OS.GetCmdlineUserArgs().Contains("--verify-release"))
        {
            VerifyRelease();
            return;
        }
        var connect = false;
        var backend = OS.GetEnvironment("ASTRA_BACKEND_URL");
        foreach (var arg in OS.GetCmdlineUserArgs())
        {
            if (arg.StartsWith("--address=", StringComparison.Ordinal))
                _hud.Address = arg["--address=".Length..];
            if (arg.StartsWith("--ticket=", StringComparison.Ordinal))
                _hud.Ticket = arg["--ticket=".Length..];
            if (arg.StartsWith("--backend=", StringComparison.Ordinal))
                backend = arg["--backend=".Length..];
            if (arg.StartsWith("--combat-trace=", StringComparison.Ordinal))
                _combatTrace = new ArenaCombatTrace(arg["--combat-trace=".Length..]);
            if (arg == "--join")
                connect = true;
        }
        if (connect)
            Join();
        else if (!string.IsNullOrWhiteSpace(backend))
            _lobby.Open(backend);
    }

    private async void VerifyRelease()
    {
        try
        {
            var digest = await ClientPackage.Digest(CancellationToken.None);
            if (digest is null)
                throw new FileNotFoundException("No client release manifest beside the game.");
            GameClient.LoadNativeLibrary(FindNativeLibrary());
            var origin = OS.GetCmdlineUserArgs().FirstOrDefault(arg => arg.StartsWith("--backend=", StringComparison.Ordinal));
            if (origin is not null)
            {
                using var backend = new BackendClient(origin["--backend=".Length..], digest);
                await backend.CheckReleaseAsync();
            }
            GD.Print($"Astra release SHA-256 {digest}");
            GetTree().Quit(0);
        }
        catch (Exception error)
        {
            GD.PushError(error.GetBaseException().Message);
            GetTree().Quit(1);
        }
    }

    private static void RegisterInput()
    {
        AddKeys("arena_left", Key.A, Key.Left);
        AddKeys("arena_right", Key.D, Key.Right);
        AddKeys("arena_up", Key.W, Key.Up);
        AddKeys("arena_down", Key.S, Key.Down);
        AddKeys("arena_attack", Key.Space, Key.J);
        AddKeys("arena_buff", Key.Q);
        AddKeys("arena_restart", Key.R);
        AddKeys("arena_interact", Key.F);
        AddKeys("expedition_bow", Key.E);
        AddKeys("expedition_charged_bow", Key.T);
        AddKeys("formation_1", Key.Key1);
        AddKeys("formation_2", Key.Key2);
        AddKeys("formation_3", Key.Key3);
        AddKeys("spatial_attack", Key.J);
        AddKeys("spatial_interact", Key.E);
        AddKeys("spatial_rise", Key.Space);
        AddKeys("spatial_lower", Key.C);
        AddKeys("spatial_flight", Key.F);
    }

    private static void AddKeys(string action, params Key[] keys)
    {
        if (InputMap.HasAction(action))
            return;
        InputMap.AddAction(action);
        foreach (var key in keys)
            InputMap.ActionAddEvent(action, new InputEventKey { PhysicalKeycode = key });
    }

    private readonly record struct JoinDetails(string Address, string Room, string Ticket, bool AllowDirectIp, string? ExpectedUdpHost = null)
    {
        internal bool AutomaticSeat => string.IsNullOrEmpty(Ticket);
    }
}
