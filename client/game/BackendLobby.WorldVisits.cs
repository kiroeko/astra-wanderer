using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private OptionButton _visitFriend = null!;
    private OptionButton _incomingVisit = null!;
    private OptionButton _outgoingVisit = null!;
    private Button _worldVisitsToggle = null!;
    private ConfirmationDialog _closeVisits = null!;
    private BackendPersonalWorld? _worldToClose;
    private BackendPublicAccount[] _visitFriends = [];
    private BackendWorldVisitRequest[] _incomingVisits = [];
    private BackendWorldVisitRequest[] _outgoingVisits = [];

    private void InitializeWorldVisits()
    {
        _closeVisits = new ConfirmationDialog
        {
            Title = "关闭世界来访",
            DialogText = "当前访客将离开。重新开放后，已授权的玩家可以再次来访。",
        };
        AddChild(_closeVisits);
        _closeVisits.Confirmed += () => Run(stop => _worldToClose is { } world
            ? ChangeWorldVisitPolicyAsync(world, false, stop) : Task.CompletedTask);
        _worldVisitsToggle = AddControlButton(_personalWorldPermissions, "关闭来访", () =>
        {
            if (SelectedPersonalWorld is not { } world)
                return;
            if (world.VisitsEnabled)
            {
                _worldToClose = world;
                _closeVisits.PopupCentered();
            }
            else
                Run(stop => ChangeWorldVisitPolicyAsync(world, true, stop));
        }, "WorldVisitPolicy");

        var request = AddRow(_personalWorldPanel);
        _visitFriend = AddPicker(request, "WorldVisitFriend");
        AddControlButton(request, "申请来访", () => Run(RequestWorldVisitAsync), "RequestWorldVisit");

        var incoming = AddRow(_personalWorldPanel);
        _incomingVisit = AddPicker(incoming, "IncomingWorldVisits");
        AddControlButton(incoming, "同意来访", () => Run(stop => ResolveWorldVisitAsync(true, stop)));
        AddControlButton(incoming, "拒绝", () => Run(stop => ResolveWorldVisitAsync(false, stop)));

        var outgoing = AddRow(_personalWorldPanel);
        _outgoingVisit = AddPicker(outgoing, "OutgoingWorldVisits");
        AddControlButton(outgoing, "撤回申请", () => Run(CancelWorldVisitAsync));
    }

    private void ResetWorldVisits()
    {
        _visitFriends = [];
        _incomingVisits = [];
        _outgoingVisits = [];
        _worldToClose = null;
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
        SetOptions(_visitFriend, friends.Select(friend => friend.DisplayName), 0, "暂无好友");
        SetOptions(_incomingVisit, _incomingVisits.Select(request => $"{request.Applicant} 申请来访"), 0, "暂无待处理申请");
        SetOptions(_outgoingVisit, _outgoingVisits.Select(request => $"等待 {request.OwnerName} 确认"), 0, "暂无已发申请");
    }

    private async Task RequestWorldVisitAsync(CancellationToken stop)
    {
        if (Picked(_visitFriend, _visitFriends) is not { } friend)
        {
            _message.Text = "请选择要访问的好友。";
            return;
        }
        await _backend!.RequestWorldVisitAsync(friend.Id, stop);
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = "已申请来访。世界主人同意后，可从世界列表进入。";
    }

    private async Task ResolveWorldVisitAsync(bool allow, CancellationToken stop)
    {
        if (Picked(_incomingVisit, _incomingVisits) is not { } request)
            return;
        await _backend!.ResolveWorldVisitAsync(request.WorldId, request.ApplicantId, allow, stop: stop);
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = allow ? "已允许来访。" : "已拒绝来访申请。";
    }

    private async Task CancelWorldVisitAsync(CancellationToken stop)
    {
        if (Picked(_outgoingVisit, _outgoingVisits) is not { } request)
            return;
        await _backend!.CancelWorldVisitRequestAsync(request.WorldId, stop);
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = "已撤回来访申请。";
    }

    private async Task ChangeWorldVisitPolicyAsync(BackendPersonalWorld world, bool open, CancellationToken stop)
    {
        await _backend!.SetWorldVisitPolicyAsync(world.WorldId, open, stop);
        await RefreshPersonalWorldsAsync(stop);
        _message.Text = !open ? "已关闭世界来访。" : SelectedPersonalWorld?.VisitsOpen == true
            ? "已开放世界来访。" : "已保存来访偏好，主线期间来访仍暂停。";
    }
}
