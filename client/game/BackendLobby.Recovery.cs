using Astra.Network;
using Godot;

namespace Astra.Game;

public partial class BackendLobby
{
    private const int AccountTab = 7;
    private bool _showRecovery;
    private Control _recovery = null!;
    private Label _emailStatus = null!;
    private Button _sendEmailProof = null!;
    private LineEdit _emailVerificationCode = null!;
    private Button _confirmEmailProof = null!;

    private void BuildAccountEmail()
    {
        var tab = AddCommunityTab("账号");
        _emailStatus = new Label();
        tab.AddChild(_emailStatus);
        _sendEmailProof = AddControlButton(tab, "发送邮箱验证码", () => Run(async stop =>
        {
            await _backend!.RequestEmailVerificationAsync(stop);
            _message.Text = "请查收找回邮箱里的验证码。";
        }));
        _emailVerificationCode = new LineEdit { PlaceholderText = "邮件中的验证码", MaxLength = 43, Secret = true };
        tab.AddChild(_emailVerificationCode);
        _confirmEmailProof = AddControlButton(tab, "验证邮箱", () => Run(async stop =>
        {
            await _backend!.ConfirmEmailAsync(_emailVerificationCode.Text.Trim(), stop);
            _emailVerificationCode.Clear();
            await RefreshAccountEmailAsync(stop);
        }));
    }

    private async Task RefreshAccountEmailAsync(CancellationToken stop)
    {
        _emailStatus.Text = "";
        _sendEmailProof.Hide();
        _emailVerificationCode.Hide();
        _confirmEmailProof.Hide();
        var proof = await _backend!.EmailVerificationAsync(stop);
        _emailStatus.Text = proof.Verified ? "找回邮箱已验证。" : proof.Available ? "验证邮箱后可用它找回密码。" : "邮箱验证暂不可用。";
        _sendEmailProof.Visible = _emailVerificationCode.Visible = _confirmEmailProof.Visible = proof.Available && !proof.Verified;
    }

    private void InitializePasswordRecovery()
    {
        _recovery = GetNode<Control>("%Recovery");
        var open = GetNode<Button>("%OpenRecovery");
        var back = GetNode<Button>("%ReturnToSignIn");
        var send = GetNode<Button>("%SendResetCode");
        var confirm = GetNode<Button>("%ResetPassword");
        var username = GetNode<LineEdit>("%RecoveryUsername");
        var code = GetNode<LineEdit>("%RecoveryCode");
        var password = GetNode<LineEdit>("%NewPassword");
        _buttons = [.. _buttons, open, back, send, confirm];
        open.Pressed += () =>
        {
            username.Text = _username.Text;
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
            if (string.IsNullOrWhiteSpace(username.Text))
            {
                _message.Text = "填写用户名。";
                return;
            }
            using var recovery = new BackendClient(_origin.Text.Trim());
            await recovery.RequestPasswordResetAsync(username.Text.Trim(), stop);
            stop.ThrowIfCancellationRequested();
            _message.Text = "如果该账号已验证找回邮箱，系统会发送重置码。";
        });
        confirm.Pressed += () => Run(async stop =>
        {
            using var recovery = new BackendClient(_origin.Text.Trim());
            await recovery.ResetPasswordAsync(code.Text.Trim(), password.Text, stop);
            stop.ThrowIfCancellationRequested();
            _username.Text = username.Text.Trim();
            code.Clear();
            password.Clear();
            _showRecovery = false;
            _message.Text = "密码已重置，请重新登录。";
        });
    }
}
