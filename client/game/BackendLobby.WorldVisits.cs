using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private OptionButton _visitFriend = null!;
    private LineEdit _visitOwner = null!;
    private OptionButton _incomingVisit = null!;
    private OptionButton _outgoingVisit = null!;
    private OptionButton _worldVisitPolicy = null!;
    private ConfirmationDialog _confirmVisitPolicy = null!;
    private (BackendPersonalWorld World, string Policy)? _visitPolicyChange;
    private BackendPublicAccount[] _visitFriends = [];
    private BackendWorldVisitRequest[] _incomingVisits = [];
    private BackendWorldVisitRequest[] _outgoingVisits = [];
    private static readonly (string Key, string Label)[] WorldVisitPolicies =
    [
        ("anyone_request", "允许所有人申请"),
        ("friends_request", "允许好友申请"),
        ("friends_open", "好友可直接加入"),
        ("closed", "禁止来访"),
    ];

    private void InitializeWorldVisits()
    {
        _confirmVisitPolicy = new ConfirmationDialog { Title = "更改世界来访权限" };
        AddChild(_confirmVisitPolicy);
        _confirmVisitPolicy.Confirmed += () => Run(stop => _visitPolicyChange is { } change
            ? ChangeWorldVisitPolicyAsync(change.World, change.Policy, stop) : Task.CompletedTask);
        _worldVisitPolicy = AddPicker(_personalWorldPermissions, "WorldVisitPolicy");
        foreach (var policy in WorldVisitPolicies)
            _worldVisitPolicy.AddItem(policy.Label);
        AddControlButton(_personalWorldPermissions, "保存来访设置", () =>
        {
            if (SelectedPersonalWorld is not { } world || _worldVisitPolicy.Selected < 0)
                return;
            var policy = WorldVisitPolicies[_worldVisitPolicy.Selected].Key;
            if (policy == world.VisitPolicy)
                return;
            if (policy == "closed" || world.VisitPolicy == "friends_open" ||
                (policy is "friends_request" or "friends_open") && world.VisitPolicy == "anyone_request")
            {
                _visitPolicyChange = (world, policy);
                _confirmVisitPolicy.DialogText = policy == "closed" ? "当前访客将离开。" : world.VisitPolicy == "friends_open"
                    ? "通过好友直入进入的访客将离开。" : "当前来访的非好友将离开。";
                _confirmVisitPolicy.PopupCentered();
            }
            else
                Run(stop => ChangeWorldVisitPolicyAsync(world, policy, stop));
        });

        var request = AddRow(_personalWorldPanel);
        _visitFriend = AddPicker(request, "WorldVisitFriend");
        _visitOwner = AddField(request, "WorldVisitOwner", "主人账号 ID", 64);
        AddControlButton(request, "申请来访", () => Run(RequestWorldVisitAsync), "RequestWorldVisit");

        var incoming = AddRow(_personalWorldPanel);
        _incomingVisit = AddPicker(incoming, "IncomingWorldVisits");
        AddControlButton(incoming, "同意来访", () => Run(stop => ResolveWorldVisitAsync(true, stop)));
        AddControlButton(incoming, "拒绝", () => Run(stop => ResolveWorldVisitAsync(false, stop)));

        var outgoing = AddRow(_personalWorldPanel);
        _outgoingVisit = AddPicker(outgoing, "OutgoingWorldVisits");
        AddControlButton(outgoing, "撤回申请", () => Run(CancelWorldVisitAsync));
        InitializeHomeVisits();
    }

    private void ResetWorldVisits()
    {
        _visitFriends = [];
        _incomingVisits = [];
        _outgoingVisits = [];
        _visitPolicyChange = null;
        _visitOwner.Clear();
        _homeMaps = [];
    }

    private async Task RefreshWorldVisitsAsync(CancellationToken stop)
    {
        var backend = _backend!;
        var requests = await backend.WorldVisitRequestsAsync(stop);
        var friends = await backend.FriendsAsync(stop);
        stop.ThrowIfCancellationRequested();
        var account = backend.Session?.Id;
        _visitFriends = friends;
        _incomingVisits = requests.Where(request => request.OwnerId == account).ToArray();
        _outgoingVisits = requests.Where(request => request.ApplicantId == account).ToArray();
        SetOptions(_visitFriend, new[] { "选择好友" }.Concat(friends.Select(friend => friend.DisplayName)), 0, "选择好友");
        await RefreshHomeVisitsAsync(stop);
        SetOptions(_incomingVisit, _incomingVisits.Select(request => $"{request.Applicant} 申请访问 {VisitMapName(request.MapKey)}"), 0, "暂无待处理申请");
        SetOptions(_outgoingVisit, _outgoingVisits.Select(request => $"{request.OwnerName} · {VisitMapName(request.MapKey)}"), 0, "暂无已发申请");
    }

    private string VisitMapName(string? key) => key is null ? "开放地图" : _homeMaps.FirstOrDefault(map => map.Key == key)?.Name ?? key;

    private string VisitOwner()
    {
        var owner = _visitOwner.Text.Trim();
        if (owner.Length == 0 && _visitFriend.Selected > 0 && _visitFriend.Selected <= _visitFriends.Length)
            owner = _visitFriends[_visitFriend.Selected - 1].Id;
        return owner;
    }

    private async Task RequestWorldVisitAsync(CancellationToken stop)
    {
        var owner = VisitOwner();
        if (owner.Length == 0)
        {
            _message.Text = "请选择好友，或填写主人账号 ID。";
            return;
        }
        await _backend!.RequestWorldVisitAsync(owner, stop);
        _visitOwner.Clear();
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = _outgoingVisits.Any(request => request.OwnerId == owner && request.MapKey is null)
            ? "已申请来访。世界主人同意后，可从世界列表进入。"
            : "已有来访资格时，可从世界列表或好友页进入。";
    }

    private async Task ResolveWorldVisitAsync(bool allow, CancellationToken stop)
    {
        if (Picked(_incomingVisit, _incomingVisits) is not { } request)
            return;
        await _backend!.ResolveWorldVisitAsync(request.WorldId, request.ApplicantId, allow, stop: stop, map: request.MapKey);
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = allow ? "已允许来访。" : "已拒绝来访申请。";
    }

    private async Task CancelWorldVisitAsync(CancellationToken stop)
    {
        if (Picked(_outgoingVisit, _outgoingVisits) is not { } request)
            return;
        await _backend!.CancelWorldVisitRequestAsync(request.WorldId, stop, map: request.MapKey);
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = "已撤回来访申请。";
    }

    private async Task ChangeWorldVisitPolicyAsync(BackendPersonalWorld world, string policy, CancellationToken stop)
    {
        _visitPolicyChange = null;
        var saved = await _backend!.SetWorldVisitPolicyAsync(world.WorldId, policy, stop);
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = policy == "closed" ? "已关闭世界来访。" : saved.VisitsOpen
            ? "已保存来访设置。" : "已保存来访设置，主线期间来访仍暂停。";
    }
}
