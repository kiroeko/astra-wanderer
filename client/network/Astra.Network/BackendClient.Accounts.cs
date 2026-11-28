using System.Net;
using System.Security.Cryptography;

namespace Astra.Network;

public sealed record BackendAccount(string Id, string DisplayName, string Email, string Role, bool Guest = false)
{
    public override string ToString() => $"Backend account {Id}";
}

public sealed record BackendEmailVerification(bool Available, bool Verified, DateTimeOffset? VerifiedAt = null);

public sealed partial class BackendClient
{
    /// <summary>Create a guest credential to save securely before opening a guest session.</summary>
    public static string CreateGuestKey() =>
        Convert.ToBase64String(RandomNumberGenerator.GetBytes(32)).TrimEnd('=').Replace('+', '-').Replace('/', '_');

    /// <summary>Open a guest session. Providing a display name also allows a new guest account to be created.</summary>
    public async Task LoginGuestAsync(string guestKey, string? displayName = null, CancellationToken stop = default)
    {
        object request = displayName is null ? new { GuestKey = guestKey } : new { GuestKey = guestKey, DisplayName = displayName };
        await _sessionLock.WaitAsync(stop);
        try
        {
            Session = await SendAsync<BackendSession>(HttpMethod.Post, "v1/sessions/guest", request, null, stop);
        }
        finally { _sessionLock.Release(); }
    }

    public Task<BackendAccount> AccountAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendAccount>(HttpMethod.Get, "v1/accounts/me", null, stop);

    /// <summary>Add an email and password to the active guest account while keeping its current session.</summary>
    public async Task<BackendAccount> UpgradeGuestAsync(string guestKey, string email, string password, CancellationToken stop = default)
    {
        await _sessionLock.WaitAsync(stop);
        try
        {
            var session = await ActiveSessionAsync(stop);
            var account = await SendAsync<BackendAccount>(HttpMethod.Post, "v1/accounts/guest/upgrade",
                new { GuestKey = guestKey, Email = email, Password = password }, session.AccessToken, stop);
            Session = session with { Guest = account.Guest, DisplayName = account.DisplayName };
            return account;
        }
        catch (BackendException error) when (error.Status == HttpStatusCode.Unauthorized)
        {
            Session = null;
            throw;
        }
        finally { _sessionLock.Release(); }
    }

    public Task<BackendEmailVerification> EmailVerificationAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendEmailVerification>(HttpMethod.Get, "v1/accounts/email-verification", null, stop);

    public Task RequestEmailVerificationAsync(CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, "v1/accounts/email-verification/requests", null, stop);

    public Task ConfirmEmailAsync(string code, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, "v1/accounts/email-verification", new { Code = code }, stop);
}
