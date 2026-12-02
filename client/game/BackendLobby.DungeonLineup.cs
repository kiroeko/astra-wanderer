using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private string? _lineupActivity;
    private VBoxContainer _dungeonLineupPanel = null!;
    private OptionButton _dungeonLineupSource = null!;
    private HBoxContainer _dungeonLineupMembers = null!;
    private OptionButton[] _dungeonSlots = [];
    private Label _lockedDungeonMembers = null!;
    private Label _dungeonLineupError = null!;
    private BackendFormation[] _otherDungeonTeams = [];
    private DungeonSlotOption[] _dungeonOptions = [];
    private int _editableDungeonSlots;
    private int _lockedDungeonSlots;

    private sealed record DungeonSlotOption(string Label, BackendDungeonSlot? Slot);

    private bool CustomDungeonLineup => _dungeonLineupSource.Selected == _otherDungeonTeams.Length + 1;

    private void InitializeDungeonLineup()
    {
        var actions = _activitySolo.GetParent();
        var panel = (Container)actions.GetParent();
        _dungeonLineupPanel = new VBoxContainer { Name = "DungeonLineup", Visible = false };
        panel.AddChild(_dungeonLineupPanel);
        panel.MoveChild(_dungeonLineupPanel, actions.GetIndex());
        _dungeonLineupSource = AddPicker(_dungeonLineupPanel, "DungeonLineupSource");
        _dungeonLineupSource.ItemSelected += _ => UpdateActivityActions();

        _lockedDungeonMembers = new Label { Name = "LockedDungeonMembers", AutowrapMode = TextServer.AutowrapMode.WordSmart };
        _dungeonLineupPanel.AddChild(_lockedDungeonMembers);
        _dungeonLineupMembers = AddRow(_dungeonLineupPanel);
        _dungeonSlots = Enumerable.Range(1, FormationSize).Select(index => AddPicker(_dungeonLineupMembers, $"DungeonSlot{index}")).ToArray();
        foreach (var slot in _dungeonSlots)
            slot.ItemSelected += _ => UpdateActivityActions();
        _dungeonLineupError = new Label { Name = "DungeonLineupError", Visible = false };
        _dungeonLineupPanel.AddChild(_dungeonLineupError);
    }

    private bool UpdateDungeonLineup(BackendActivity? activity, bool canEdit, bool visible)
    {
        _dungeonLineupPanel.Visible = visible && _backend?.Session is not null && activity?.Dungeon is not null;
        if (activity?.Dungeon is not { } dungeon)
        {
            _lineupActivity = null;
            return true;
        }
        if (_lineupActivity != activity.Key)
        {
            _lineupActivity = activity.Key;
            LoadDungeonLineupOptions(dungeon.Lineup);
        }
        _dungeonLineupSource.Visible = _editableDungeonSlots > 0;
        _dungeonLineupSource.Disabled = _busy || !canEdit;
        _dungeonLineupMembers.Visible = _editableDungeonSlots > 0 && CustomDungeonLineup;
        foreach (var slot in _dungeonSlots)
            slot.Disabled = _busy || !canEdit;

        var selected = CustomDungeonLineup ? DungeonDraftMembers() : [];
        var error = selected.Distinct().Count() < selected.Length ? "同一角色只能选一次。" :
            CustomDungeonLineup && _lockedDungeonSlots == 0 && selected.Length == 0 ? "请选择至少一名出战角色。" : "";
        _dungeonLineupError.Text = error;
        _dungeonLineupError.Visible = error.Length != 0;
        return error.Length == 0;
    }

    private void LoadDungeonLineupOptions(BackendDungeonLineup? lineup)
    {
        var active = _formations.FirstOrDefault(team => team.Active);
        _otherDungeonTeams = _formations.Where(team => !team.Active).ToArray();
        var world = active is null ? "大世界出战队" : $"大世界出战队 · {active.Name}";
        SetOptions(_dungeonLineupSource, _otherDungeonTeams.Select(team => team.Name).Prepend(world).Append("临时配队"), 0, world);
        var locked = (lineup?.LockedSlots ?? []).Where(key => key.Length != 0).ToArray();
        _lockedDungeonSlots = locked.Length;
        _editableDungeonSlots = (lineup is { Slots: > 0 } ? lineup.Slots : FormationSize) - _lockedDungeonSlots;
        var trials = lineup?.Trials ?? [];
        var lockedNames = locked.Select(key => trials.FirstOrDefault(trial => trial.Key == key)?.Template ?? key);
        _lockedDungeonMembers.Text = $"固定试用角色　{string.Join("、", lockedNames)}";
        _lockedDungeonMembers.Visible = locked.Length != 0;

        _dungeonOptions = [
            new("空位", null),
            .. _characterList.Select(character => new DungeonSlotOption(character.Name, new(CharacterId: character.Id))),
            .. trials.Where(trial => !locked.Contains(trial.Key, StringComparer.Ordinal))
                .Select(trial => new DungeonSlotOption($"{trial.Template}（试用）", new(Trial: trial.Key))),
        ];
        for (var index = 0; index < _dungeonSlots.Length; index++)
        {
            var picker = _dungeonSlots[index];
            picker.Visible = index < _editableDungeonSlots;
            var id = active?.CharacterIds.ElementAtOrDefault(index);
            var selected = id is null ? 0 : Array.FindIndex(_dungeonOptions, option => option.Slot?.CharacterId == id);
            SetOptions(picker, _dungeonOptions.Select(option => option.Label), selected, "空位");
        }
    }

    private BackendDungeonSlot[] DungeonDraftMembers() => _dungeonSlots.Take(_editableDungeonSlots)
        .Select(picker => Picked(picker, _dungeonOptions)?.Slot).OfType<BackendDungeonSlot>().ToArray();

    private BackendDungeonSelection? SelectedDungeonLineup()
    {
        var index = _dungeonLineupSource.Selected;
        if (_editableDungeonSlots == 0 || index <= 0)
            return null;
        return CustomDungeonLineup ? new(Slots: DungeonDraftMembers()) : new(FormationId: _otherDungeonTeams[index - 1].Id);
    }
}
