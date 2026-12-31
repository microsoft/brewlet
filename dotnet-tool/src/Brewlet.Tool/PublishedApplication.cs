namespace Brewlet.Tool;

/// <summary>
/// A framework-dependent <c>dotnet publish</c> directory: its entry assembly and the
/// files that came from NuGet packages, which go in their own layer so they cache
/// separately from the application's own assemblies.
/// </summary>
/// <param name="Directory">Absolute publish directory.</param>
/// <param name="EntryAssembly">File name of the entry assembly, such as <c>App.dll</c>.</param>
/// <param name="PackageFiles">Publish-relative paths (forward slashes) of package assets.</param>
internal sealed record PublishedApplication(
    string Directory,
    string EntryAssembly,
    IReadOnlySet<string> PackageFiles);
