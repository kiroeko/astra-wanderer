using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private HBoxContainer _homeVisitActions = null!;
    private HBoxContainer _homeVisitSettings = null!;
    private OptionButton _homeMap = null!;
    private OptionButton _homePolicy = null!;
    private Button _openMyHome = null!;
    private Button _enterFriendHome = null!;
    private BackendPersonalMap[] _homeMaps = [];
    private static readonly (string Key, string Label)[] HomePolicies =
    [
        ("closed", "禁止来访"),
        ("friends_request", "好友可申请"),
        ("friends_open", "好友可直接进入"),
    ];

    private void InitializeHomeVisits()
    {
        _homeVisitActions = AddRow(_personalWorldPanel);
        _homeMap = AddPicker(_homeVisitActions, "HomeMap");
        _homeMap.ItemSelected += _ => Run(RefreshHomePolicyAsync);
        _openMyHome = AddControlButton(_homeVisitActions, "进入我的家园", () => Run(stop => EnterHomeAsync(true, stop)), "OpenOwnHome");
        _enterFriendHome = AddControlButton(_homeVisitActions, "访问家园", () => Run(stop => EnterHomeAsync(false, stop)), "EnterFriendHome");
        AddControlButton(_homeVisitActions, "申请家园来访", () => Run(RequestHomeVisitAsync));

        _homeVisitSettings = AddRow(_personalWorldPanel);
        _homePolicy = AddPicker(_homeVisitSettings, "HomeVisitPolicy");
        foreach (var policy in HomePolicies)
            _homePolicy.AddItem(policy.Label);
        AddControlButton(_homeVisitSettings, "保存家园权限", () => Run(SaveHomePolicyAsync));
        AddControlButton(_homeVisitSettings, "允许所选好友装修", () => Run(stop => SetHomeEditorAsync(true, stop)));
        AddControlButton(_homeVisitSettings, "收回装修权", () => Run(stop => SetHomeEditorAsync(false, stop)));
        _homeVisitActions.Hide();
        _homeVisitSettings.Hide();
    }

    private BackendPersonalMap? SelectedHome => Picked(_homeMap, _homeMaps);

    private BackendPersonalWorld? OwnHomeWorld(BackendPersonalMap home) => _personalWorlds.FirstOrDefault(world =>
        !world.Temporary && world.OwnerId == _backend?.Session?.Id && world.Mode == home.WorldMode);

    private async Task RefreshHomeVisitsAsync(CancellationToken stop)
    {
        var prior = SelectedHome?.Key;
        _homeMaps = await _backend!.PersonalMapsAsync(stop);
        SetOptions(_homeMap, _homeMaps.Select(map => map.Name), Array.FindIndex(_homeMaps, map => map.Key == prior), "暂无家园");
        _homeVisitActions.Visible = _homeMaps.Length != 0;
        _openMyHome.Visible = _enterFriendHome.Visible = _roomCommunity is null;
        await RefreshHomePolicyAsync(stop);
    }

    private async Task RefreshHomePolicyAsync(CancellationToken stop)
    {
        _homeVisitSettings.Visible = SelectedHome is { } home && OwnHomeWorld(home) is not null;
        if (SelectedHome is not { } map || OwnHomeWorld(map) is not { } world)
            return;
        var setting = await _backend!.MapVisitPolicyAsync(world.WorldId, map.Key, stop);
        if (SelectedHome?.Key == map.Key)
            _homePolicy.Select(Array.FindIndex(HomePolicies, policy => policy.Key == setting.Policy));
    }

    private async Task EnterHomeAsync(bool own, CancellationToken stop)
    {
        if (_roomCommunity is not null || SelectedHome is not { } home || CampaignSeatCharacter is not { } character)
            return;
        var owner = own ? _backend!.Session!.Id : VisitOwner();
        if (owner.Length == 0)
        {
            _message.Text = "请选择要访问的好友。";
            return;
        }
        EnterPersonalWorld(await _backend!.EnterWorldMapAsync(owner, home.Key, stop), character, stop);
    }

    private async Task RequestHomeVisitAsync(CancellationToken stop)
    {
        var owner = VisitOwner();
        if (SelectedHome is not { } home || owner.Length == 0)
        {
            _message.Text = "请选择家园和要访问的好友。";
            return;
        }
        await _backend!.RequestWorldMapVisitAsync(owner, home.Key, stop);
        await RefreshWorldVisitsAsync(stop);
        _message.Text = "已检查来访权限，可直接尝试进入家园。需要批准的申请已发给房主。";
    }

    private async Task SaveHomePolicyAsync(CancellationToken stop)
    {
        if (SelectedHome is not { } home || OwnHomeWorld(home) is not { } world || _homePolicy.Selected < 0)
            return;
        await _backend!.SetMapVisitPolicyAsync(world.WorldId, home.Key, HomePolicies[_homePolicy.Selected].Key, stop);
        _message.Text = "已保存家园来访权限。";
    }

    private async Task SetHomeEditorAsync(bool allow, CancellationToken stop)
    {
        var friend = _visitFriend.Selected - 1;
        if (friend < 0 || friend >= _visitFriends.Length)
        {
            _message.Text = "请先选择好友。";
            return;
        }
        if (SelectedHome is not { } home || OwnHomeWorld(home) is not { } world)
            return;
        await _backend!.SetMapEditorAsync(world.WorldId, home.Key, _visitFriends[friend].Id, allow, stop);
        _message.Text = allow ? "已授予这位好友装修权。" : "已收回这位好友的装修权。";
    }
}
