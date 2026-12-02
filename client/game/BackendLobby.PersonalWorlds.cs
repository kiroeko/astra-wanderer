using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private VBoxContainer _personalWorldPanel = null!;
    private OptionButton _personalWorldList = null!;
    private HBoxContainer _personalWorldPermissions = null!;
    private Button _openMyWorld = null!;
    private Button _enterKnownWorld = null!;
    private Button _manageVisitsInGame = null!;
    private BackendPersonalWorld[] _personalWorlds = [];
    private bool _showPersonalWorlds;

    private void InitializePersonalWorlds()
    {
        AddControlButton((Container)_worlds, "世界来访", () => Run(ShowPersonalWorldsAsync), "PersonalWorldsMenu");
        _manageVisitsInGame = AddControlButton((Container)_back.GetParent(), "世界来访",
            () => Run(ShowPersonalWorldsAsync), "ManageVisitsInGame");
        _manageVisitsInGame.Hide();

        _personalWorldPanel = new VBoxContainer { Name = "PersonalWorlds", Visible = false };
        var content = _message.GetParent();
        content.AddChild(_personalWorldPanel);
        content.MoveChild(_personalWorldPanel, _message.GetIndex());
        var characters = AddRow(_personalWorldPanel);
        _openMyWorld = AddControlButton(characters, "进入我的世界", () => Run(OpenStartingWorldAsync), "OpenPersonalWorld");

        var worlds = AddRow(_personalWorldPanel);
        _personalWorldList = AddPicker(worlds, "PersonalWorldList");
        _personalWorldList.ItemSelected += _ => UpdatePersonalWorldPermissions();
        _enterKnownWorld = AddControlButton(worlds, "进入所选世界", () => Run(VisitSelectedWorldAsync), "VisitPersonalWorld");
        AddControlButton(worlds, "刷新", () => Run(RefreshPersonalWorldsAsync), "RefreshPersonalWorlds");

        _personalWorldPermissions = AddRow(_personalWorldPanel);
        InitializeWorldVisits();
        AddControlButton(_personalWorldPanel, "返回", () =>
        {
            _showPersonalWorlds = false;
            _showCommunity = _roomCommunity is not null;
            UpdatePanels();
        });
    }

    private async Task ShowPersonalWorldsAsync(CancellationToken stop)
    {
        _showPersonalWorlds = true;
        _showCommunity = false;
        UpdatePanels();
        await RefreshPersonalWorldsAsync(stop);
    }

    private void ResetPersonalWorlds()
    {
        _personalWorlds = [];
        _showPersonalWorlds = false;
        ResetWorldVisits();
    }

    private async Task RefreshPersonalWorldsAsync(CancellationToken stop)
    {
        var selected = SelectedPersonalWorld?.WorldId;
        var worlds = await _backend!.PersonalWorldsAsync(stop);
        stop.ThrowIfCancellationRequested();
        _personalWorlds = worlds;
        var account = _backend.Session?.Id;
        SetOptions(_personalWorldList, worlds.Select(world =>
        {
            var owner = world.OwnerId == account ? "我的世界" : world.Name ?? world.OwnerId;
            return $"{owner} · {ModeName(world.Mode)}{(world.VisitsOpen ? "" : " · 来访已关闭")}";
        }), Array.FindIndex(worlds, world => world.WorldId == selected), "暂无已授权的世界");
        UpdatePersonalWorldPermissions();
        await RefreshWorldVisitsAsync(stop);
    }

    private BackendPersonalWorld? SelectedPersonalWorld => _personalWorldList.Selected >= 0 &&
        _personalWorldList.Selected < _personalWorlds.Length ? _personalWorlds[_personalWorldList.Selected] : null;

    private void UpdatePersonalWorldPermissions()
    {
        var world = SelectedPersonalWorld;
        _personalWorldPermissions.Visible = world is { Temporary: false } && world.OwnerId == _backend?.Session?.Id;
        _worldVisitPolicy.Select(Array.FindIndex(WorldVisitPolicies, choice => choice.Key == world?.VisitPolicy));
    }

    private Task VisitSelectedWorldAsync(CancellationToken stop)
    {
        if (SelectedPersonalWorld is { } world)
        {
            if (world.OwnerId != _backend?.Session?.Id && !world.VisitsOpen)
            {
                _message.Text = "世界主人暂时关闭了来访。";
                return Task.CompletedTask;
            }
            return JoinPersonalWorldAsync(world, stop);
        }
        _message.Text = "选择一个已授权的世界。";
        return Task.CompletedTask;
    }

    private async Task JoinPersonalWorldAsync(BackendPersonalWorld world, CancellationToken stop)
    {
        var character = CampaignSeatCharacter;
        if (character is null)
        {
            _message.Text = "请选择已拥有的角色。";
            return;
        }
        EnterPersonalWorld(await _backend!.VisitPersonalWorldAsync(world.WorldId, character.Id, stop), character, stop);
    }

    private BackendCharacter? CampaignSeatCharacter =>
        _characterList.FirstOrDefault(character => character.Id == _playerSave?.ProtagonistId);

    private async Task OpenStartingWorldAsync(CancellationToken stop)
    {
        var character = CampaignSeatCharacter;
        if (_playerSave is null || character is null)
        {
            _message.Text = "正在等待玩家存档，请刷新后重试。";
            return;
        }
        EnterPersonalWorld(await ContinueSavedWorldAsync(stop), character, stop);
    }

    internal BackendQuest? StartingQuest(BackendGrant grant) =>
        _playerSave is { RequiredQuest: { } quest } save && grant.Room.WorldId == save.WorldId &&
        grant.Room.Mode == save.WorldMode && grant.CharacterId == save.ProtagonistId ? quest : null;

    internal bool ShouldPlayArrival(BackendGrant grant) => StartingQuest(grant)?.Current?.Scene == "arrival";

    internal Task<BackendGrant?> ReviveAsync(BackendGrant grant, string request) =>
        _backend!.ReviveAsync(grant, request, _lifetime.Token);

    internal async Task<BackendQuest?> UpdateStartingQuestAsync(BackendGrant grant, bool beginDialogue)
    {
        if (_backend is not { } backend || StartingQuest(grant) is not { Current: { } step } quest)
            return null;
        try
        {
            var updated = beginDialogue
                ? await backend.BeginQuestDialogueAsync(grant, quest.Key, step.Key, quest.Attempt, _lifetime.Token)
                : await backend.CompleteQuestStepAsync(grant, quest.Key, step.Key, quest.Attempt, _lifetime.Token);
            if (!ReferenceEquals(backend, _backend) || _playerSave is null)
                return null;
            _playerSave = _playerSave with { RequiredQuest = updated.Status == "completed" ? null : updated };
            if (updated.RewardReceipt is not null)
                NotifyInventoryChanged(grant.CharacterId);
            return updated;
        }
        catch (Exception error) when (IsBackendError(error))
        {
            return null;
        }
    }

    private void EnterPersonalWorld(BackendGrant grant, BackendCharacter character, CancellationToken stop)
    {
        stop.ThrowIfCancellationRequested();
        Hide();
        RoomRequested?.Invoke(grant, character.Name);
    }

    internal async Task<BackendGrant> RecoverPersonalWorldAsync(BackendGrant grant, CancellationToken stop)
    {
        using var cancellation = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token, stop);
        return await _backend!.WaitForPersonalWorldRecoveryAsync(grant, TimeSpan.FromSeconds(75), cancellation.Token);
    }

    internal async Task<BackendGrant> ContinueSavedWorldAsync(CancellationToken stop)
    {
        using var cancellation = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token, stop);
        return (await _backend!.ContinuePlayerAsync(cancellation.Token)).Grant;
    }

    internal Task<BackendWorldObjectReceipt> ActivateWorldObjectAsync(BackendGrant grant, string key, string request) =>
        _backend!.ActivateWorldObjectAsync(grant.Room.Id, grant.CharacterId, key, request, _lifetime.Token);

    internal bool OwnsRoomWorld(BackendGrant grant) =>
        grant.Room.Personal && _backend?.Session is { } session && grant.Room.Owner == session.Id;

    internal Task ActivateRevivalPointAsync(BackendGrant grant, string point) =>
        _backend!.ActivateRevivalPointAsync(grant, point, _lifetime.Token);
}
