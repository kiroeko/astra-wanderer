using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private bool _showRecovery;
    private Control _recovery = null!;

    private void InitializePasswordRecovery()
    {
        _recovery = GetNode<Control>("%Recovery");
        var open = GetNode<Button>("%OpenRecovery");
        var back = GetNode<Button>("%ReturnToSignIn");
        var send = GetNode<Button>("%SendResetCode");
        var confirm = GetNode<Button>("%ResetPassword");
        var email = GetNode<LineEdit>("%RecoveryEmail");
        var code = GetNode<LineEdit>("%RecoveryCode");
        var password = GetNode<LineEdit>("%NewPassword");
        _buttons = [.. _buttons, open, back, send, confirm];
        open.Pressed += () =>
        {
            email.Text = _email.Text;
            _password.Clear();
            _showRecovery = true;
            _message.Text = "";
            UpdatePanels();
        };
        back.Pressed += () =>
        {
            code.Clear();
            password.Clear();
            _showRecovery = false;
            _message.Text = "";
            UpdatePanels();
        };
        send.Pressed += () => Run(async stop =>
        {
            if (string.IsNullOrWhiteSpace(email.Text))
            {
                _message.Text = "填写账号邮箱。";
                return;
            }
            using var recovery = new BackendClient(_origin.Text.Trim());
            await recovery.RequestPasswordResetAsync(email.Text.Trim(), stop);
            stop.ThrowIfCancellationRequested();
            _message.Text = "如果该邮箱已关联账号，将收到重置码。";
        });
        confirm.Pressed += () => Run(async stop =>
        {
            using var recovery = new BackendClient(_origin.Text.Trim());
            await recovery.ResetPasswordAsync(code.Text.Trim(), password.Text, stop);
            stop.ThrowIfCancellationRequested();
            _email.Text = email.Text.Trim();
            code.Clear();
            password.Clear();
            _showRecovery = false;
            _message.Text = "密码已重置，请重新登录。";
        });
    }
}
