using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class ArenaHud : Control
{
    internal event Action? ConnectRequested;
    internal event Action? LobbyRequested;
    internal event Action? CommunityRequested;
    internal event Action? LeaveRequested;
    internal event Action? AttackRequested;
    internal event Action? BuffRequested;
    internal event Action<uint>? ProjectileRequested;
    internal event Action? RestartRequested;
    internal event Action? InteractionRequested;
    internal event Action<int>? FarmPlotRequested;
    internal event Action<string>? PlaceFurnitureRequested;
    internal event Action? ReclaimFurnitureRequested;

    private Control _shade = null!;
    private Control _connection = null!;
    private Control _arena = null!;
    private Control _farm = null!;
    private Label _farmTitle = null!;
    private Label _farmStatus = null!;
    private readonly Button[] _farmPlots = new Button[6];
    private LineEdit _address = null!;
    private LineEdit _room = null!;
    private LineEdit _ticket = null!;
    private Control _directFields = null!;
    private Button _openLobby = null!;
    private Button _openCommunity = null!;
    private Button _cancelOnlineSeat = null!;
    private Button _connect = null!;
    private Button _melee = null!;
    private Button _buff = null!;
    private Button _bow = null!;
    private Button _chargedBow = null!;
    private readonly Dictionary<uint, Button> _projectileButtons = [];
    private readonly HashSet<uint> _visibleProjectiles = [];
    private Control _actions = null!;
    private Button _interact = null!;
    private Control _homeFurniture = null!;
    private OptionButton _furnitureTypes = null!;
    private Button _placeFurniture = null!;
    private Button _reclaimFurniture = null!;
    private BackendFurnitureType[]? _furnitureOptions;
    private Label _progress = null!;
    private Label _message = null!;
    private Label _roomStatus = null!;
    private Label _playerName = null!;
    private ProgressBar _playerHealth = null!;
    private Label _playerHealthLabel = null!;
    private ProgressBar _targetHealth = null!;
    private Control _target = null!;
    private Label _targetName = null!;
    private Label _targetHealthLabel = null!;
    private Label _feedback = null!;
    private Control _outcome = null!;
    private Label _outcomeLabel = null!;
    private Button _restart = null!;
    private double _feedbackRemaining;
    private string _activeRoom = "";
    private int _lastLatency;
    private int _lastOccupancy;
    private bool _managed;
    private bool _expedition;

    internal string Address
    {
        get => _address.Text;
        set => _address.Text = value;
    }

    internal string Room => _room.Text;
    internal string Ticket
    {
        get => _ticket.Text;
        set => _ticket.Text = value;
    }

    public override void _Ready()
    {
        _shade = GetNode<Control>("%ConnectionShade");
        _connection = GetNode<Control>("%Connection");
        _arena = GetNode<Control>("%ArenaHud");
        _farm = GetNode<Control>("%FarmHud");
        _farmTitle = GetNode<Label>("%FarmTitle");
        _farmStatus = GetNode<Label>("%FarmStatus");
        _address = GetNode<LineEdit>("%Address");
        _room = GetNode<LineEdit>("%Room");
        _ticket = GetNode<LineEdit>("%Ticket");
        _directFields = GetNode<Control>("Connection/Content/ConnectionFields");
        _openLobby = GetNode<Button>("%OpenLobby");
        _openCommunity = GetNode<Button>("%OpenCommunity");
        _cancelOnlineSeat = GetNode<Button>("%CancelOnlineSeat");
        _connect = GetNode<Button>("%Connect");
        _melee = GetNode<Button>("%Melee");
        _buff = GetNode<Button>("%Buff");
        _bow = GetNode<Button>("%Bow");
        _chargedBow = GetNode<Button>("%ChargedBow");
        _actions = GetNode<Control>("ArenaHud/Actions");
        _interact = GetNode<Button>("%Interact");
        _homeFurniture = GetNode<Control>("%HomeFurniture");
        _furnitureTypes = GetNode<OptionButton>("%FurnitureTypes");
        _placeFurniture = GetNode<Button>("%PlaceFurniture");
        _reclaimFurniture = GetNode<Button>("%ReclaimFurniture");
        _progress = GetNode<Label>("%ExplorationProgress");
        _message = GetNode<Label>("%ConnectionMessage");
        _roomStatus = GetNode<Label>("%RoomStatusLabel");
        _playerName = GetNode<Label>("ArenaHud/Player/Contents/Vitals/Name");
        _playerHealth = GetNode<ProgressBar>("%PlayerHealth");
        _playerHealthLabel = GetNode<Label>("%PlayerHealthLabel");
        _targetHealth = GetNode<ProgressBar>("%TargetHealth");
        _target = GetNode<Control>("ArenaHud/Target");
        _targetName = GetNode<Label>("ArenaHud/Target/Vitals/Name");
        _targetHealthLabel = GetNode<Label>("%TargetHealthLabel");
        _feedback = GetNode<Label>("%Feedback");
        _outcome = GetNode<Control>("%Outcome");
        _outcomeLabel = GetNode<Label>("%OutcomeLabel");
        _restart = GetNode<Button>("%Restart");

        _connect.Pressed += () => ConnectRequested?.Invoke();
        _openLobby.Pressed += () => LobbyRequested?.Invoke();
        _openCommunity.Pressed += () => CommunityRequested?.Invoke();
        _cancelOnlineSeat.Pressed += () => LeaveRequested?.Invoke();
        GetNode<Button>("%Leave").Pressed += () => LeaveRequested?.Invoke();
        _melee.Pressed += () => AttackRequested?.Invoke();
        _buff.Pressed += () => BuffRequested?.Invoke();
        _projectileButtons.Add(ArenaClient.OrdinaryBowAction, _bow);
        _projectileButtons.Add(ArenaClient.ChargedBowAction, _chargedBow);
        _bow.Pressed += () => ProjectileRequested?.Invoke(ArenaClient.OrdinaryBowAction);
        _chargedBow.Pressed += () => ProjectileRequested?.Invoke(ArenaClient.ChargedBowAction);
        _restart.Pressed += () => RestartRequested?.Invoke();
        _interact.Pressed += () => InteractionRequested?.Invoke();
        _placeFurniture.Pressed += () =>
        {
            if (_furnitureOptions is { } items && _furnitureTypes.Selected >= 0)
                PlaceFurnitureRequested?.Invoke(items[_furnitureTypes.Selected].Item);
        };
        _reclaimFurniture.Pressed += () => ReclaimFurnitureRequested?.Invoke();
        GetNode<Button>("%FarmLeave").Pressed += () => LeaveRequested?.Invoke();
        GetNode<Button>("%FarmCommunity").Pressed += () => CommunityRequested?.Invoke();
        var plots = GetNode<GridContainer>("%FarmPlots");
        for (var index = 0; index < _farmPlots.Length; index++)
        {
            var plot = index;
            var button = new Button { Name = $"Plot{plot + 1}", CustomMinimumSize = new Vector2(140, 58) };
            button.Pressed += () => FarmPlotRequested?.Invoke(plot);
            _farmPlots[index] = button;
            plots.AddChild(button);
        }
        foreach (var field in new[] { _address, _room, _ticket })
            field.TextSubmitted += _ => ConnectRequested?.Invoke();
    }

    internal void ShowConnection(string message, bool busy, bool resume, bool reconnecting = false)
    {
        _arena.Hide();
        _farm.Hide();
        _feedback.Hide();
        _shade.Show();
        _connection.Show();
        _message.Text = message;
        _connect.Text = busy ? "连接中…" : resume ? "重新连接" : _managed ? "返回大厅" : "进入房间";
        _connect.Disabled = busy;
        _openLobby.Disabled = busy;
        _cancelOnlineSeat.Visible = _managed || reconnecting;
        _cancelOnlineSeat.Text = _managed ? "离开当前场景" : "取消重连";
        _address.Editable = _room.Editable = _ticket.Editable = !busy;
    }

    internal void SetManagedConnection(bool managed, string character = "阿斯特拉·玛琳")
    {
        _managed = managed;
        _directFields.Visible = _openLobby.Visible = !managed;
        _cancelOnlineSeat.Visible = managed;
        _openCommunity.Visible = managed;
        _playerName.Text = character;
    }

    internal void ShowArena(string room, bool expedition)
    {
        _farm.Hide();
        _connection.Hide();
        _shade.Hide();
        _outcome.Hide();
        _activeRoom = room;
        _expedition = expedition;
        _buff.Show();
        ClearProjectileButtons();
        _target.Visible = !expedition;
        _targetName.Text = expedition ? "林地守卫" : "演武人偶";
        _lastLatency = -1;
        UpdateRoomStatus(0, 1);
        _arena.Show();
    }

    internal void ShowSpatial(string room)
    {
        ShowArena(room, expedition: true);
        _buff.Hide();
        SetInteraction("互动", "E");
    }

    internal void ShowFarm(string room)
    {
        _connection.Hide();
        _arena.Hide();
        _shade.Show();
        _farmTitle.Text = room;
        _farm.Show();
    }

    internal void UpdateFarmPlot(int index, string label, bool enabled)
    {
        _farmPlots[index].Text = label;
        _farmPlots[index].Disabled = !enabled;
    }

    internal void SetHomeFurnitureActions(BackendFurnitureType[]? items, bool canEdit, bool hasFurniture, bool canReclaim, bool placing, bool busy)
    {
        if (!ReferenceEquals(items, _furnitureOptions))
        {
            _furnitureOptions = items;
            _furnitureTypes.Clear();
            foreach (var item in items ?? [])
                _furnitureTypes.AddItem(item.Name);
        }
        _homeFurniture.Visible = canEdit || hasFurniture;
        _furnitureTypes.Visible = _placeFurniture.Visible = canEdit && items is { Length: > 0 };
        _placeFurniture.Text = placing ? "取消摆放" : "摆放家具";
        _placeFurniture.Disabled = busy;
        _reclaimFurniture.Visible = hasFurniture;
        _reclaimFurniture.Disabled = busy || !canReclaim;
    }

    internal void SetFarmStatus(string message) => _farmStatus.Text = message;

    internal void UpdatePlayer(ActorState state) => UpdateHealth(_playerHealth, _playerHealthLabel, state);
    internal void UpdateTarget(ActorState state) => UpdateHealth(_targetHealth, _targetHealthLabel, state);
    internal void SetExpeditionTarget(ActorState? target)
    {
        _target.Visible = target.HasValue;
        if (target is { } state)
            UpdateTarget(state);
    }

    internal void SetMeleeEnabled(bool enabled) => _melee.Disabled = !enabled;
    internal void SetBuffEnabled(bool enabled) => _buff.Disabled = !enabled;
    internal void BeginProjectileButtons() => _visibleProjectiles.Clear();

    internal void ClearProjectileButtons()
    {
        BeginProjectileButtons();
        EndProjectileButtons();
    }

    internal void SetProjectileButton(uint action, string key, bool enabled, bool charging)
    {
        var label = action switch
        {
            ArenaClient.OrdinaryBowAction => "长弓  [E]",
            ArenaClient.ChargedBowAction => "蓄力箭  [T]",
            _ => key,
        };
        if (!_projectileButtons.TryGetValue(action, out var button))
        {
            button = new Button { Name = $"ProjectileAction{action}", FocusMode = FocusModeEnum.None, SizeFlagsHorizontal = SizeFlags.ExpandFill,
                CustomMinimumSize = new Vector2(68, 0), ClipText = true, TooltipText = key };
            button.Pressed += () => ProjectileRequested?.Invoke(action);
            _bow.GetParent().AddChild(button);
            _bow.GetParent().MoveChild(button, _interact.GetIndex());
            _projectileButtons.Add(action, button);
        }
        _visibleProjectiles.Add(action);
        button.Show();
        button.Disabled = !enabled;
        var text = charging ? "蓄力中…" : label;
        if (button.Text != text)
            button.Text = text;
    }

    internal void EndProjectileButtons()
    {
        foreach (var (action, button) in _projectileButtons)
            if (!_visibleProjectiles.Contains(action))
                button.Hide();
        var width = (_expedition ? 220 : 171) + Math.Max(0, _visibleProjectiles.Count - 1) * 49;
        if (_actions.OffsetRight != width)
        {
            _actions.OffsetLeft = -width;
            _actions.OffsetRight = width;
        }
    }

    internal void SetInteraction(string? label, string key = "F")
    {
        _interact.Visible = label is not null;
        _interact.Text = label is null ? "" : $"{label}  [{key}]";
    }

    internal void UpdateExplorationProgress(BackendProgress? progress)
    {
        _progress.Visible = progress is not null;
        _progress.Text = progress is null ? "" : $"等级 {progress.Level} · 经验 {progress.Experience}";
    }

    internal void UpdateRoomStatus(double milliseconds, int players)
    {
        var rounded = (int)Math.Round(milliseconds);
        if (rounded == _lastLatency && players == _lastOccupancy)
            return;
        _lastLatency = rounded;
        _lastOccupancy = players;
        var occupancy = _expedition ? $"{_activeRoom} · 可见 {players} 人" : $"{_activeRoom} · {players}/2";
        _roomStatus.Text = rounded > 0 ? $"{occupancy} · {rounded} ms" : occupancy;
    }

    internal void ShowFeedback(string text)
    {
        _feedback.Text = text;
        _feedback.Show();
        _feedbackRemaining = 1.6;
    }

    internal void ClearFeedback() => _feedback.Hide();

    internal void TickFeedback(double delta)
    {
        if (!_feedback.Visible)
            return;
        _feedbackRemaining -= delta;
        if (_feedbackRemaining <= 0)
            _feedback.Hide();
    }

    internal void UpdateOutcome(string? text, bool canRestart, bool restarting, string? restartLabel = null)
    {
        _outcome.Visible = text is not null;
        if (text is not null && _outcomeLabel.Text != text)
            _outcomeLabel.Text = text;
        _restart.Visible = canRestart;
        _restart.Disabled = restarting;
        _restart.Text = restartLabel ?? (_expedition
            ? (restarting ? "正在重生…" : "重生  [R]")
            : (restarting ? "正在重开…" : "再来一场  [R]"));
    }

    private static void UpdateHealth(ProgressBar bar, Label label, ActorState state)
    {
        if (bar.Value == state.Health && bar.MaxValue == state.MaxHealth)
            return;
        bar.MaxValue = Math.Max(1, state.MaxHealth);
        bar.Value = state.Health;
        label.Text = $"{state.Health} / {state.MaxHealth}";
    }
}
