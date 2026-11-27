namespace Astra.Network;

public sealed partial class BackendClient
{
    public Task RequestPasswordResetAsync(string email, CancellationToken stop = default) =>
        SendAsync<object>(HttpMethod.Post, "v1/accounts/password-reset/requests", new { Email = email }, null, stop);

    public Task ResetPasswordAsync(string code, string password, CancellationToken stop = default) =>
        SendAsync<object>(HttpMethod.Post, "v1/accounts/password-reset", new { Code = code, Password = password }, null, stop);
}
