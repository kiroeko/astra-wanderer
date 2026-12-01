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
    private LineEdit _personalWorldVisitor = null!;
    private CheckButton _personalWorldEdit = null!;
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
        _personalWorldVisitor = AddField(_personalWorldPermissions, "PersonalWorldVisitor", "访客账号 ID", 64);
        _personalWorldEdit = new CheckButton { Text = "可改世界状态" };
        _personalWorldPermissions.AddChild(_personalWorldEdit);
        AddControlButton(_personalWorldPermissions, "授权", () => Run(stop => UpdateVisitorAsync(true, stop)), "GrantPersonalWorldVisit");
        AddControlButton(_personalWorldPermissions, "撤销", () => Run(stop => UpdateVisitorAsync(false, stop)), "RevokePersonalWorldVisit");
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
        _personalWorldVisitor.Clear();
        _personalWorldEdit.ButtonPressed = false;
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
        _personalWorldPermissions.Visible = world is not null && world.OwnerId == _backend?.Session?.Id;
        _worldVisitsToggle.Visible = world is { Temporary: false } && _personalWorldPermissions.Visible;
        _worldVisitsToggle.Text = world?.VisitsOpen == true ? "关闭来访" : "开放来访";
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
        var grant = await _backend!.OpenPersonalWorldAsync(_playerSave.WorldMode, character.Id, stop);
        EnterPersonalWorld(grant, character, stop);
    }

    internal BackendQuest? StartingQuest(BackendGrant grant) =>
        _playerSave is { RequiredQuest: { } quest } save && grant.Room.WorldId == save.WorldId &&
        grant.Room.Mode == save.WorldMode && grant.CharacterId == save.ProtagonistId ? quest : null;

    internal bool ShouldPlayArrival(BackendGrant grant) => StartingQuest(grant)?.Current?.Scene == "arrival";

    internal async Task<BackendGrant?> ReviveAsync(BackendGrant grant)
    {
        var backend = _backend!;
        var save = await backend.ReviveAsync(grant, _lifetime.Token);
        _playerSave = save;
        if (save.RevivalRoom == grant.Room.Id)
            return null;
        return (await backend.ContinuePlayerAsync(_lifetime.Token)).Grant;
    }

    internal async Task<bool> UpdateStartingQuestAsync(BackendGrant grant, bool beginDialogue)
    {
        if (_backend is not { } backend || StartingQuest(grant) is not { Current: { } step } quest)
            return false;
        try
        {
            var updated = beginDialogue
                ? await backend.BeginQuestDialogueAsync(grant, quest.Key, step.Key, _lifetime.Token)
                : await backend.CompleteQuestStepAsync(grant, quest.Key, step.Key, _lifetime.Token);
            if (!ReferenceEquals(backend, _backend) || _playerSave is null)
                return false;
            _playerSave = _playerSave with { RequiredQuest = updated.Status == "completed" ? null : updated };
            return true;
        }
        catch (Exception error) when (IsBackendError(error))
        {
            return false;
        }
    }

    private async Task SharePartyWorldAsync(CancellationToken stop)
    {
        if (!HasParty(out var party) || PartyWorldMode is not { } mode)
            return;
        if (CampaignSeatCharacter is not { } character)
        {
            _message.Text = "请先选择角色。";
            return;
        }

        await _backend!.SharePersonalWorldWithPartyAsync(mode.Key, party.Id, stop);
        try
        {
            EnterPersonalWorld(await _backend.OpenPersonalWorldAsync(mode.Key, character.Id, stop), character, stop);
        }
        catch (BackendException error)
        {
            _message.Text = "已向当前队员共享。" + Describe(error);
        }
    }

    private async Task VisitPartyWorldAsync(CancellationToken stop)
    {
        if (!HasParty(out var party) || PartyWorldMode is not { } mode)
            return;
        if (CampaignSeatCharacter is not { } character)
        {
            _message.Text = "请先选择角色。";
            return;
        }

        try
        {
            var grant = await _backend!.VisitPartyPersonalWorldAsync(mode.Key, party.Id, character.Id, stop);
            EnterPersonalWorld(grant, character, stop);
        }
        catch (BackendException error) when (error.Code == "not_found")
        {
            _message.Text = "请让队长共享个人世界，或确认你仍有该世界的访问权限。";
        }
    }

    private void EnterPersonalWorld(BackendGrant grant, BackendCharacter character, CancellationToken stop)
    {
        stop.ThrowIfCancellationRequested();
        Hide();
        RoomRequested?.Invoke(grant, character.Name);
    }

    private async Task UpdateVisitorAsync(bool allow, CancellationToken stop)
    {
        var account = _personalWorldVisitor.Text.Trim();
        if (SelectedPersonalWorld is not { } world || world.OwnerId != _backend?.Session?.Id || account.Length == 0)
        {
            _message.Text = "选择自己的世界并填写访客账号 ID。";
            return;
        }
        if (allow)
            await _backend!.SetPersonalWorldVisitorAsync(world.WorldId, account, _personalWorldEdit.ButtonPressed, stop);
        else
            await _backend!.RevokePersonalWorldVisitorAsync(world.WorldId, account, stop);
        stop.ThrowIfCancellationRequested();
        _personalWorldVisitor.Clear();
        _message.Text = allow ? "已更新访客权限。" : "已撤销访客权限。";
    }

    internal async Task<BackendGrant> RecoverPersonalWorldAsync(BackendGrant grant, CancellationToken stop)
    {
        using var cancellation = CancellationTokenSource.CreateLinkedTokenSource(_lifetime.Token, stop);
        return await _backend!.WaitForPersonalWorldRecoveryAsync(grant, TimeSpan.FromSeconds(75), cancellation.Token);
    }

    internal Task<BackendWorldObjectReceipt> ActivateWorldObjectAsync(BackendGrant grant, string key, string request) =>
        _backend!.ActivateWorldObjectAsync(grant.Room.Id, grant.CharacterId, key, request, _lifetime.Token);
}
