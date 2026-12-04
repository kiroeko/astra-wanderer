using System.Net;
using System.Security.Cryptography;
using System.Text.Json;

namespace Astra.Network;

public sealed record BackendAccount(string Id, string DisplayName, string Role, bool Guest = false)
{
    public string? Username { get; init; }
    public required string ProfileRevision { get; init; }
    public override string ToString() => $"Backend account {Id}";
}

public sealed record BackendEmailVerification(bool Available, bool Verified, DateTimeOffset? VerifiedAt = null);

public sealed record BackendAccountDeletion(string State, DateTimeOffset RequestedAt, DateTimeOffset PurgeAfter,
    DateTimeOffset? CompletedAt = null, DateTimeOffset? CancelledAt = null);

public sealed partial class BackendClient
{
    /// <summary>Create a guest credential to save securely before opening a guest session.</summary>
    public static string CreateGuestKey() => CreateRandomAccountKey();

    /// <summary>Create a private key to save before requesting deletion so its status can be checked after sign-out.</summary>
    public static string CreateAccountDeletionKey() => CreateRandomAccountKey();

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

    /// <summary>Change the display name using the last revision and a request key kept across retries.</summary>
    public Task<BackendAccount> UpdateDisplayNameAsync(string displayName, string revision, string request, CancellationToken stop = default) =>
        AuthorizedAsync<BackendAccount>(HttpMethod.Patch, "v1/accounts/me", new { DisplayName = displayName, Revision = revision }, stop, request,
            updateSession: static (session, account) => session with { DisplayName = account.DisplayName });

    /// <summary>Download the complete v1 export. The caller chooses where to save the private document.</summary>
    public Task<JsonElement> ExportAccountDataAsync(string password, CancellationToken stop = default) =>
        AuthorizedAsync<JsonElement>(HttpMethod.Post, "v1/accounts/me/export", new { Password = password }, stop,
            completion: HttpCompletionOption.ResponseHeadersRead);

    public Task<JsonElement> ExportGuestAccountDataAsync(string guestKey, CancellationToken stop = default) =>
        AuthorizedAsync<JsonElement>(HttpMethod.Post, "v1/accounts/me/export", new { GuestKey = guestKey }, stop,
            completion: HttpCompletionOption.ResponseHeadersRead);

    /// <summary>Request permanent deletion of the confirmed account. Acceptance signs out the client.</summary>
    public Task<BackendAccountDeletion> DeleteAccountAsync(string confirmAccountId, string password, string deletionKey,
        CancellationToken stop = default) => AuthorizedAsync<BackendAccountDeletion>(HttpMethod.Delete, "v1/accounts/me",
            new { ConfirmAccountId = confirmAccountId, Password = password, DeletionKey = deletionKey }, stop, endSession: true);

    public Task<BackendAccountDeletion> DeleteGuestAccountAsync(string confirmAccountId, string guestKey, string deletionKey,
        CancellationToken stop = default) => AuthorizedAsync<BackendAccountDeletion>(HttpMethod.Delete, "v1/accounts/me",
            new { ConfirmAccountId = confirmAccountId, GuestKey = guestKey, DeletionKey = deletionKey }, stop, endSession: true);

    /// <summary>Check the request with its deletion key. This operation works after the game session is revoked.</summary>
    public Task<BackendAccountDeletion> AccountDeletionAsync(string deletionKey, CancellationToken stop = default) =>
        SendAsync<BackendAccountDeletion>(HttpMethod.Get, "v1/account-deletions/current", null, deletionKey, stop);

    public Task<BackendAccountDeletion> CancelAccountDeletionAsync(string deletionKey, string password, CancellationToken stop = default) =>
        SendAsync<BackendAccountDeletion>(HttpMethod.Post, "v1/account-deletions/current/cancel", new { Password = password }, deletionKey, stop);

    /// <summary>Add a username and password to the active guest account while keeping its current session.</summary>
    public Task<BackendAccount> UpgradeGuestAsync(string guestKey, string username, string password, string? email = null, CancellationToken stop = default) =>
        AuthorizedAsync<BackendAccount>(HttpMethod.Post, "v1/accounts/guest/upgrade",
            new { GuestKey = guestKey, Username = username, Password = password, Email = email }, stop,
            updateSession: static (session, account) => session with
            {
                Guest = account.Guest, Username = account.Username, DisplayName = account.DisplayName,
            });

    public Task<BackendEmailVerification> EmailVerificationAsync(CancellationToken stop = default) =>
        AuthorizedAsync<BackendEmailVerification>(HttpMethod.Get, "v1/accounts/email-verification", null, stop);

    public Task RequestEmailVerificationAsync(CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, "v1/accounts/email-verification/requests", null, stop);

    public Task ConfirmEmailAsync(string code, CancellationToken stop = default) =>
        AuthorizedAsync<object>(HttpMethod.Post, "v1/accounts/email-verification", new { Code = code }, stop);

    private static string CreateRandomAccountKey() =>
        Convert.ToBase64String(RandomNumberGenerator.GetBytes(32)).TrimEnd('=').Replace('+', '-').Replace('/', '_');
}
