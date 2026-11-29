using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private VBoxContainer _personalWorldPanel = null!;
    private OptionButton _personalWorldList = null!;
    private OptionButton _personalWorldCharacters = null!;
    private HBoxContainer _personalWorldPermissions = null!;
    private LineEdit _personalWorldVisitor = null!;
    private CheckButton _personalWorldEdit = null!;
    private BackendPersonalWorld[] _personalWorlds = [];
    private bool _showPersonalWorlds;

    private void InitializePersonalWorlds()
    {
        AddControlButton((Container)_worlds, "个人世界", () => Run(async stop =>
        {
            _showPersonalWorlds = true;
            SetOptions(_personalWorldCharacters, _characterList.Select(item => item.Name), _characters.Selected, "先创建一个角色");
            UpdatePanels();
            await RefreshPersonalWorldsAsync(stop);
        }), "PersonalWorldsMenu");

        _personalWorldPanel = new VBoxContainer { Name = "PersonalWorlds", Visible = false };
        var content = _message.GetParent();
        content.AddChild(_personalWorldPanel);
        content.MoveChild(_personalWorldPanel, _message.GetIndex());
        var characters = AddRow(_personalWorldPanel);
        _personalWorldCharacters = AddPicker(characters, "PersonalWorldCharacter");
        AddControlButton(characters, "进入我的林地世界", () => Run(stop => JoinPersonalWorldAsync(null, stop)), "OpenPersonalWorld");

        var worlds = AddRow(_personalWorldPanel);
        _personalWorldList = AddPicker(worlds, "PersonalWorldList");
        _personalWorldList.ItemSelected += _ => UpdatePersonalWorldPermissions();
        AddControlButton(worlds, "进入所选世界", () => Run(VisitSelectedWorldAsync), "VisitPersonalWorld");
        AddControlButton(worlds, "刷新", () => Run(RefreshPersonalWorldsAsync), "RefreshPersonalWorlds");

        _personalWorldPermissions = AddRow(_personalWorldPanel);
        _personalWorldVisitor = AddField(_personalWorldPermissions, "PersonalWorldVisitor", "访客账号 ID", 64);
        _personalWorldEdit = new CheckButton { Text = "可改世界状态" };
        _personalWorldPermissions.AddChild(_personalWorldEdit);
        AddControlButton(_personalWorldPermissions, "授权", () => Run(stop => UpdateVisitorAsync(true, stop)), "GrantPersonalWorldVisit");
        AddControlButton(_personalWorldPermissions, "撤销", () => Run(stop => UpdateVisitorAsync(false, stop)), "RevokePersonalWorldVisit");
        AddControlButton(_personalWorldPanel, "返回房间列表", () => { _showPersonalWorlds = false; UpdatePanels(); });
    }

    private void ResetPersonalWorlds()
    {
        _personalWorlds = [];
        _showPersonalWorlds = false;
        _personalWorldVisitor.Clear();
        _personalWorldEdit.ButtonPressed = false;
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
            return $"{owner} · {ModeName(world.Mode)} · {(world.CanEdit ? "可改世界状态" : "访客")}";
        }), Array.FindIndex(worlds, world => world.WorldId == selected), "暂无已授权的世界");
        UpdatePersonalWorldPermissions();
    }

    private BackendPersonalWorld? SelectedPersonalWorld => _personalWorldList.Selected >= 0 &&
        _personalWorldList.Selected < _personalWorlds.Length ? _personalWorlds[_personalWorldList.Selected] : null;

    private void UpdatePersonalWorldPermissions() => _personalWorldPermissions.Visible =
        SelectedPersonalWorld is { } world && world.OwnerId == _backend?.Session?.Id;

    private Task VisitSelectedWorldAsync(CancellationToken stop)
    {
        if (SelectedPersonalWorld is { } world)
            return JoinPersonalWorldAsync(world, stop);
        _message.Text = "选择一个已授权的世界。";
        return Task.CompletedTask;
    }

    private async Task JoinPersonalWorldAsync(BackendPersonalWorld? world, CancellationToken stop)
    {
        var index = _personalWorldCharacters.Selected;
        if (index < 0 || index >= _characterList.Length)
        {
            _message.Text = "请先创建并选择一个角色。";
            return;
        }
        var character = _characterList[index];
        var grant = world is null
            ? await _backend!.OpenPersonalWorldAsync("expedition", character.Id, stop)
            : await _backend!.VisitPersonalWorldAsync(world.WorldId, character.Id, stop);
        EnterPersonalWorld(grant, character, stop);
    }

    private async Task SharePartyWorldAsync(CancellationToken stop)
    {
        if (!HasParty(out var party) || PartyWorldMode is not { } mode)
            return;
        if (SelectedPartyCharacter is not { } character)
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
        if (SelectedPartyCharacter is not { } character)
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
