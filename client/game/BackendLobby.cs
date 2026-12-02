using System.Net;
using System.Text.Json;
using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby : Control
{
    internal event Action<BackendGrant, string>? RoomRequested;

    private readonly CancellationTokenSource _lifetime = new();
    private BackendClient? _backend;
    private Control _login = null!;
    private Control _worlds = null!;
    private LineEdit _origin = null!;
    private LineEdit _username = null!;
    private LineEdit _contactEmail = null!;
    private LineEdit _password = null!;
    private LineEdit _displayName = null!;
    private BackendPlayerSave? _playerSave;
    private OptionButton _characters = null!;
    private Label _identity = null!;
    private Label _message = null!;
    private Button _logout = null!;
    private Button _back = null!;
    private Button[] _buttons = [];
    private BackendCharacter[] _characterList = [];
    private BackendMode[] _modeList = [];
    private bool _busy;

    public override void _Ready()
    {
        _login = GetNode<Control>("%Login");
        _worlds = GetNode<Control>("%Worlds");
        _origin = GetNode<LineEdit>("%Origin");
        _username = GetNode<LineEdit>("%Username");
        _contactEmail = GetNode<LineEdit>("%ContactEmail");
        _password = GetNode<LineEdit>("%Password");
        _displayName = GetNode<LineEdit>("%DisplayName");
        _characters = GetNode<OptionButton>("%Characters");
        _identity = GetNode<Label>("%Identity");
        _message = GetNode<Label>("%Message");
        var login = GetNode<Button>("%SignIn");
        var register = GetNode<Button>("%Register");
        var registerMode = GetNode<Button>("%RegisterMode");
        var recovery = GetNode<Button>("%OpenRecovery");
        var enterWorld = GetNode<Button>("%EnterPlayerWorld");
        _back = GetNode<Button>("%Back");
        _logout = GetNode<Button>("%Logout");
        _buttons = [login, register, registerMode, enterWorld, _back, _logout];
        login.Pressed += () => Run(stop => SignInAsync(false, stop));
        register.Pressed += () => Run(stop => SignInAsync(true, stop));
        registerMode.Toggled += enabled =>
        {
            _displayName.Visible = enabled;
            _contactEmail.Visible = enabled;
            register.Visible = enabled;
            login.Visible = !enabled;
            recovery.Visible = !enabled;
            registerMode.Text = enabled ? "返回登录" : "注册账号";
            if (!enabled)
                _contactEmail.Clear();
        };
        enterWorld.Pressed += () => Run(OpenStartingWorldAsync);
        _back.Pressed += Hide;
        _logout.Pressed += () => Run(LogoutAsync);
        InitializeActivities();
        InitializeGameDeviceLogin();
        InitializeParties();
        InitializeCommunity();
        InitializePasswordRecovery();
        InitializePersonalWorlds();
        InitializeGrowth();
        InitializeFormations();
    }

    public override void _ExitTree()
    {
        _lifetime.Cancel();
        StopLiveSubscription();
        _backend?.Dispose();
    }

    internal void Open(string? origin = null, string message = "")
    {
        if (origin is not null)
            _origin.Text = origin;
        if (_roomCommunity is not null)
        {
            _roomCommunity = null;
            _showCommunity = false;
            _showPersonalWorlds = false;
        }
        UpdatePanels();
        _message.Text = message;
        Show();
        _matchChanged = true;
        _partyPollDue = 0;
        UploadPoseReports();
    }

    internal Task ReleaseAsync(BackendGrant grant) => grant is { Room: { Personal: true, WorldId: { Length: > 0 } world }, Map: not null }
        ? _backend!.LeavePersonalWorldAsync(world, grant.CharacterId, _lifetime.Token)
        : _backend!.LeaveAsync(grant.Room.Id, grant.CharacterId, _lifetime.Token);

    internal async Task<DateTimeOffset> PrepareUdpAsync(BackendNode node, CancellationToken stop = default)
    {
        using var cancellation = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token, stop);
        return await _backend!.PrepareUdpAsync(node, cancellation.Token);
    }

    internal async Task<BackendRoomSeatLocation?> LocateRoomSeatAsync(BackendGrant grant, CancellationToken stop)
    {
        using var cancellation = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token, stop);
        return await _backend!.LocateRoomSeatAsync(grant.Room.Id, grant.CharacterId, cancellation.Token);
    }

    internal Task<BackendExploration> ExplorationAsync(BackendGrant grant) =>
        _backend!.ExplorationAsync(grant.Room.Id, grant.CharacterId, _lifetime.Token);

    internal MapCollisionStream? CreateMapCollision(BackendMap? map) => _backend?.CreateMapCollision(map);

    internal Task<BackendSceneIndex> FetchSceneIndexAsync(BackendMap map, CancellationToken stop) =>
        _backend!.FetchSceneIndexAsync(map, stop);

    internal Task<BackendPickup> PickUpAsync(BackendGrant grant, string loot) =>
        ConfirmItemAcquisitionAsync((backend, stop) => backend.PickUpAsync(grant.Room.Id, grant.CharacterId, loot, stop));

    internal Task<BackendGrant> TraverseAsync(BackendGrant grant, string portal, string request) =>
        _backend!.TraverseAsync(grant.Room.Id, grant.CharacterId, portal, request, _lifetime.Token);

    internal Task<FarmReceipt> TendFarmAsync(BackendGrant grant, string plot, string operation, string request) =>
        _backend!.TendFarmAsync(grant.Room.Id, grant.CharacterId, plot, operation, request, _lifetime.Token);

    private void UpdatePanels()
    {
        var session = _backend?.Session;
        _login.Visible = session is null && !_showRecovery;
        _recovery.Visible = session is null && _showRecovery;
        _logout.Visible = session is not null && _roomCommunity is null;
        _back.Text = _roomCommunity is null ? "返回本地试玩" : "返回游戏";
        _worlds.Visible = session is not null && !_showParty && !_showCommunity && !_showPersonalWorlds && !_showGrowth && !_showFormations;
        _partyPanel.Visible = session is not null && _showParty && !_showCommunity;
        _community.Visible = session is not null && _showCommunity;
        _communityBack.Visible = session is not null && _showCommunity && _roomCommunity is null;
        _manageVisitsInGame.Visible = _showCommunity && _roomCommunity?.Room.Personal == true;
        _openMyWorld.Visible = _enterKnownWorld.Visible = _roomCommunity is null;
        _personalWorldPanel.Visible = session is not null && _showPersonalWorlds && !_showCommunity;
        UpdateGrowthPanel(session is not null);
        UpdateFormationPanel(session is not null);
        _identity.Text = session is null ? "" : session.DisplayName;
        ShowPendingInventory();
        UpdateActivityActions();
    }

    private async void Run(Func<CancellationToken, Task> action)
    {
        if (_busy)
            return;
        _busy = true;
        foreach (var button in _buttons)
            button.Disabled = true;
        _message.Text = "请求处理中…";
        try
        {
            await action(_lifetime.Token);
            if (!_lifetime.IsCancellationRequested && _message.Text == "请求处理中…")
                _message.Text = "";
        }
        catch (Exception error) when (IsBackendError(error))
        {
            if (!_lifetime.IsCancellationRequested)
                _message.Text = Describe(error);
        }
        finally
        {
            if (!_lifetime.IsCancellationRequested)
            {
                _busy = false;
                foreach (var button in _buttons)
                    button.Disabled = false;
                UpdatePanels();
                if (_communityNeedsRefresh)
                {
                    _communityNeedsRefresh = false;
                    if (_community.Visible && Visible)
                        Run(RefreshCommunityAsync);
                }
            }
        }
    }

    private async Task SignInAsync(bool register, CancellationToken stop)
    {
        var next = new BackendClient(_origin.Text.Trim(), await ClientPackage.Digest(stop));
        CancelPoseReportUpload();
        _poseReports = null;
        _backend?.Dispose();
        _backend = next;
        _playerSave = null;
        ResetActivityMatch();
        ResetCommunity();
        ResetPersonalWorlds();
        ResetGrowth();
        _showFormations = false;
        SetFormations([]);
        var username = _username.Text.Trim();
        var password = _password.Text;
        var displayName = _displayName.Text;
        try
        {
            if (register)
                await next.RegisterAsync(username, displayName, password, _contactEmail.Text.Trim(), stop);
            await CompleteDeviceLoginAsync(next, username, password, null, stop);
        }
        finally
        {
            if (!stop.IsCancellationRequested && _deviceConfirmation is null)
                _password.Text = "";
        }
    }

    private async Task RefreshAsync(CancellationToken stop)
    {
        var selectedCharacter = SelectedCharacter()?.Id;
        var save = await _backend!.PlayerSaveAsync(stop);
        var characters = await _backend.CharactersAsync(stop);
        var modes = await _backend.ModesAsync(stop);
        var activities = await _backend.ActivitiesAsync(stop);
        var formations = await _backend.FormationsAsync(stop);
        stop.ThrowIfCancellationRequested();
        _playerSave = save;
        _modeList = modes;
        SetCharacters(characters, selectedCharacter ?? save.ResumeCharacterId);
        SetFormations(formations);
        SetActivities(activities);
    }

    private static void SetOptions(OptionButton picker, IEnumerable<string> items, int index, string empty)
    {
        picker.Clear();
        foreach (var item in items)
            picker.AddItem(item);
        if (picker.ItemCount == 0)
            picker.AddItem(empty);
        picker.Select(Math.Max(0, index));
    }

    private void SetCharacters(BackendCharacter[] characters, string? selected)
    {
        _characterList = characters;
        _lineupActivity = null;
        SetOptions(_characters, characters.Select(item => item.Name), Array.FindIndex(characters, item => item.Id == selected), "暂无角色");
    }

    private async Task LogoutAsync(CancellationToken stop)
    {
        CancelPoseReportUpload();
        await _backend!.LogoutAsync(stop);
        ResetSignedInState();
    }

    private void ResetSignedInState()
    {
        _poseReports = null;
        _characterList = [];
        _playerSave = null;
        _modeList = [];
        _showFormations = false;
        SetFormations([]);
        ResetActivityMatch();
        SetActivities([]);
        _showParty = false;
        _party = null;
        ResetCommunity();
        ResetPersonalWorlds();
        ResetGrowth();
    }

    private BackendCharacter? SelectedCharacter() => _characters.Selected >= 0 && _characters.Selected < _characterList.Length
        ? _characterList[_characters.Selected] : null;

    private string SelectedMode => SelectedActivity?.Key ?? "arena";

    private static string ModeName(string mode) => mode switch
    {
        "arena" => "港湾演练",
        "expedition" => "林地探索",
        "skyway" => "云桥试炼",
        "farm" => "共耕农场",
        _ => mode,
    };

    internal static bool IsBackendError(Exception error) => error is BackendException or HttpRequestException
        or JsonException or ArgumentException or OperationCanceledException;

    internal static string Describe(Exception error) => error switch
    {
        BackendException { Status: HttpStatusCode.Unauthorized } => "请检查用户名和密码，或重新登录。",
        BackendException { Code: "room_full" } => "当前世界或活动人数已满。",
        BackendException { Code: "room_locked" } => "当前世界或活动暂时不接收新玩家。",
        BackendException { Code: "world_recovering" } => "原世界正在恢复，请稍后重试。",
        BackendException { Code: "world_visits_closed" } => "世界主人暂时关闭了来访。",
        BackendException { Code: "world_owner_offline" } => "世界主人已下线。",
        BackendException { Code: "dungeon_reward_pending" } => "正在结算挑战，请稍后再试。",
        BackendException { Code: "dungeon_reward_cost_missing" } => "已入账的兑换资源不足。",
        BackendException { Code: "dungeon_party_not_ready" } => "队友都需要在秘境入口确认。",
        BackendException { Code: "dungeon_lineup_locked" } => "本秘境使用固定阵容。",
        BackendException { Code: "formation_limit" } => "最多保存八套常用配队。",
        BackendException { Code: "formation_active" } => "请先将另一套配队设为出战。",
        BackendException { Code: "formation_locked" } => "请在离开当前活动后调整出战队。",
        BackendException { Code: "main_quest_guests_present" } => "请等访客离开后再进入主线。",
        BackendException { Code: "portal_reentry_required" } => "传送已结束。请从大厅重新进入探索，角色将从最近保存的位置继续。",
        BackendException { Code: "client_release_mismatch" } => "客户端版本与服务器不同，请下载当前版本。",
        BackendException { Code: "client_package_invalid" } => "客户端文件校验失败，请重新下载完整安装包。",
        BackendException { Code: "interaction_out_of_range" } => "请靠近目标，或检查掉落是否已经过期。",
        BackendException { Code: "collection_unavailable" } => "当前无法领取，请等待采集点刷新。",
        BackendException { Code: "collection_locked" } => "附近的机关尚未开启宝箱。",
        BackendException { Code: "inventory_full" } => "背包或货币余额已满，请腾出空间后再试。",
        BackendException { Code: "inventory_quantity_missing" } => "背包里没有足够数量。",
        BackendException { Code: "inventory_item_protected" } => "这件重要物品不能销毁。",
        BackendException { Code: "mail_has_attachments" } => "请先领完附件，再删除邮件。",
        BackendException { Code: "furniture_unavailable" } => "背包里没有可摆放的这件家具。",
        BackendException { Code: "home_full" } => "家园已放满家具，收回一件后再试。",
        BackendException { Code: "growth_material_missing" } => "已确认的材料不足。返回林地收集后再试。",
        BackendException { Code: "growth_refinement_max" } => "这个角色的培养已达上限。",
        BackendException { Code: "invalid_reset_code" } => "重置码无效或已过期。",
        BackendException { Code: "password_recovery_unavailable" } => "当前服务器未开启邮件找回。",
        BackendException { Code: "username_taken" } => "该用户名已被使用，请换一个。",
        BackendException { Code: "conflict" } => "请求与当前状态冲突，请刷新后再试。",
        BackendException { Code: "forbidden" } => "当前账号或角色不可执行此操作。",
        BackendException { Code: "not_found" } => "找不到相应记录。",
        BackendException { Code: "invalid" } => "检查输入内容。密码至少需要 12 个字符。",
        BackendException { Code: "busy" } => "请求太频繁，稍后重试。",
        ArgumentException => "请输入 HTTPS 服务地址或本机 HTTP 地址。",
        _ => "连接账号服务失败，请重试。",
    };
}
