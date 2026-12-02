using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private const int SavedFormationLimit = 8;
    private const int FormationSize = 3;

    private BackendFormation[] _formations = [];
    private bool _showFormations;
    private VBoxContainer _formationsPanel = null!;
    private Button _formationMenu = null!;
    private OptionButton _formationPicker = null!;
    private LineEdit _formationName = null!;
    private OptionButton[] _formationSlots = [];
    private Button _saveFormation = null!;
    private Button _selectFormation = null!;
    private Button _deleteFormation = null!;

    private BackendFormation? EditedFormation => Picked(_formationPicker, _formations);

    private void InitializeFormations()
    {
        _formationMenu = AddControlButton((Container)_characters.GetParent(), "常用配队", () =>
        {
            _showFormations = true;
            LoadFormationEditor(_formations.FirstOrDefault(team => team.Active)?.Id);
            UpdatePanels();
        }, "FormationMenu");
        var content = _message.GetParent();
        _formationsPanel = new VBoxContainer { Name = "SavedFormations", Visible = false };
        _formationsPanel.AddThemeConstantOverride("separation", 8);
        content.AddChild(_formationsPanel);
        content.MoveChild(_formationsPanel, _message.GetIndex());

        _formationPicker = AddPicker(_formationsPanel, "SavedFormation");
        _formationPicker.ItemSelected += _ => ShowFormationDraft();
        _formationName = AddField(_formationsPanel, "FormationName", "队伍名称", 64);
        _formationName.TextChanged += _ => UpdateFormationActions();
        var slots = AddRow(_formationsPanel);
        _formationSlots = Enumerable.Range(1, FormationSize).Select(index => AddPicker(slots, $"FormationSlot{index}")).ToArray();
        foreach (var slot in _formationSlots)
            slot.ItemSelected += _ => UpdateFormationActions();

        var buttons = AddRow(_formationsPanel);
        _saveFormation = AddControlButton(buttons, "保存", () => Run(SaveFormationAsync), "SaveFormation");
        _selectFormation = AddControlButton(buttons, "设为出战", () => Run(SelectFormationAsync), "SelectFormation");
        _deleteFormation = AddControlButton(buttons, "删除", () => Run(DeleteFormationAsync), "DeleteFormation");
        AddControlButton(buttons, "返回", () => { _showFormations = false; UpdatePanels(); }, "FormationBack");
    }

    private void SetFormations(BackendFormation[] formations)
    {
        _formations = formations;
        _lineupActivity = null;
    }

    private void UpdateFormationPanel(bool signedIn)
    {
        _formationMenu.Disabled = _busy || !signedIn || _formations.Length == 0;
        _formationMenu.Text = $"常用配队 {_formations.Length}/{SavedFormationLimit}";
        _formationsPanel.Visible = signedIn && _showFormations && !_showCommunity;
        if (_formationsPanel.Visible)
            UpdateFormationActions();
    }

    private void LoadFormationEditor(string? selected)
    {
        var teams = _formations.Select(team => team.Active ? $"{team.Name} · 出战" : team.Name);
        if (_formations.Length < SavedFormationLimit)
            teams = teams.Append("新建配队");
        var index = Array.FindIndex(_formations, team => team.Id == selected);
        if (index < 0 && _formations.Length < SavedFormationLimit)
            index = _formations.Length;
        SetOptions(_formationPicker, teams, index, "暂无配队");
        ShowFormationDraft();
    }

    private void ShowFormationDraft()
    {
        var team = EditedFormation;
        _formationName.Text = team?.Name ?? "";
        for (var index = 0; index < _formationSlots.Length; index++)
        {
            var id = team?.CharacterIds.ElementAtOrDefault(index);
            SetOptions(_formationSlots[index], _characterList.Select(item => item.Name).Prepend("空位"),
                Array.FindIndex(_characterList, item => item.Id == id) + 1, "空位");
        }
        UpdateFormationActions();
    }

    private string[] FormationDraftMembers() => _formationSlots
        .Where(slot => slot.Selected > 0 && slot.Selected <= _characterList.Length)
        .Select(slot => _characterList[slot.Selected - 1].Id).ToArray();

    private void UpdateFormationActions()
    {
        var team = EditedFormation;
        var members = FormationDraftMembers();
        var canSave = !string.IsNullOrWhiteSpace(_formationName.Text) && members.Length > 0 &&
            members.Distinct(StringComparer.Ordinal).Count() == members.Length &&
            (team is not null || _formations.Length < SavedFormationLimit);
        _formationName.Editable = !_busy;
        _saveFormation.Disabled = _busy || !canSave;
        _selectFormation.Disabled = _deleteFormation.Disabled = _busy || team is not { Active: false };
    }

    private async Task SaveFormationAsync(CancellationToken stop)
    {
        var team = await _backend!.SaveFormationAsync(EditedFormation?.Id, _formationName.Text.Trim(), FormationDraftMembers(), stop);
        await RefreshFormationEditorAsync(team.Id, stop);
        _message.Text = "已保存配队。";
    }

    private async Task SelectFormationAsync(CancellationToken stop)
    {
        if (EditedFormation is not { } team)
            return;
        await _backend!.SelectFormationAsync(team.Id, stop);
        await RefreshFormationEditorAsync(team.Id, stop);
        _message.Text = "已设为大世界出战队。";
    }

    private async Task DeleteFormationAsync(CancellationToken stop)
    {
        if (EditedFormation is not { Active: false } team)
            return;
        await _backend!.DeleteFormationAsync(team.Id, stop);
        await RefreshFormationEditorAsync(_formations.FirstOrDefault(item => item.Active)?.Id, stop);
        _message.Text = "已删除配队。";
    }

    private async Task RefreshFormationEditorAsync(string? selected, CancellationToken stop)
    {
        var formations = await _backend!.FormationsAsync(stop);
        stop.ThrowIfCancellationRequested();
        SetFormations(formations);
        LoadFormationEditor(selected);
    }
}
