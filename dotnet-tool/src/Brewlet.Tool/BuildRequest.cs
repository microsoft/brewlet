namespace Brewlet.Tool;

/// <summary>One <c>dotnet brewlet build</c> invocation.</summary>
internal sealed record BuildRequest(
    string Image,
    string PublishDirectory,
    IReadOnlyList<string> Platforms,
    string? Entry,
    string? Launch,
    ProcessOptions Process,
    string? Store,
    string? Result);
