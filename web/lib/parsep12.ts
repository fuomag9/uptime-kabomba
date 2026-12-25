// web/lib/parsep12.ts
// Parses a PKCS#12 (.p12/.pfx) binary string using node-forge.
// Returns PEM-encoded cert, private key, and optional CA certificate.

import * as forge from 'node-forge';

export interface ParsedP12 {
  certPem: string;
  keyPem: string;
  caPem: string; // empty string if no CA cert found
}

export class P12ParseError extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'P12ParseError';
  }
}

/**
 * Parse a PKCS#12 binary string (from FileReader.readAsBinaryString) with a password.
 * Throws P12ParseError for all user-facing error conditions.
 */
export function parseP12(binaryString: string, password: string): ParsedP12 {
  let p12: forge.pkcs12.Pkcs12Pfx;
  try {
    const asn1 = forge.asn1.fromDer(binaryString);
    p12 = forge.pkcs12.pkcs12FromAsn1(asn1, password);
  } catch {
    throw new P12ParseError('Failed to parse certificate: incorrect password or invalid file');
  }

  // Extract certificate
  const certBags = p12.getBags({ bagType: forge.pki.oids.certBag });
  const certBagList = certBags[forge.pki.oids.certBag] ?? [];
  if (certBagList.length === 0 || !certBagList[0].cert) {
    throw new P12ParseError('No certificate found in file');
  }

  // Extract private key (pkcs8ShroudedKeyBag or keyBag)
  const keyBags = p12.getBags({
    bagType: forge.pki.oids.pkcs8ShroudedKeyBag,
  });
  const keyBagList = keyBags[forge.pki.oids.pkcs8ShroudedKeyBag] ?? [];

  // Fallback: unencrypted keyBag
  let keyBag: forge.pkcs12.Bag | null = null;
  if (keyBagList.length > 0 && keyBagList[0].key) {
    keyBag = keyBagList[0];
  } else {
    const plainKeyBags = p12.getBags({ bagType: forge.pki.oids.keyBag });
    const plainKeyList = plainKeyBags[forge.pki.oids.keyBag] ?? [];
    if (plainKeyList.length > 0 && plainKeyList[0].key) {
      keyBag = plainKeyList[0];
    }
  }

  const privateKey = keyBag?.key ?? null;
  if (!privateKey) {
    throw new P12ParseError(
      'No private key found in file — only client certificates with keys are supported'
    );
  }

  // Match the leaf certificate to the private key via localKeyId or RSA modulus
  const validCertBags = certBagList.filter((bag): bag is forge.pkcs12.Bag & { cert: forge.pki.Certificate } => Boolean(bag.cert));
  let leafIndex = -1;

  const keyLocalKeyId = keyBag?.attributes?.localKeyId?.[0];
  if (keyLocalKeyId) {
    leafIndex = validCertBags.findIndex(
      (bag) => bag.attributes?.localKeyId?.[0] === keyLocalKeyId
    );
  }

  if (leafIndex === -1 && 'n' in privateKey && privateKey.n) {
    const keyModulus = (privateKey as forge.pki.rsa.PrivateKey).n.toString(16);
    leafIndex = validCertBags.findIndex((bag) => {
      const pub = bag.cert.publicKey as Partial<forge.pki.rsa.PublicKey>;
      return pub.n && pub.n.toString(16) === keyModulus;
    });
  }

  if (leafIndex === -1) {
    leafIndex = 0;
  }

  const clientCert = validCertBags[leafIndex].cert;
  const certPem = forge.pki.certificateToPem(clientCert);
  const keyPem = forge.pki.privateKeyToPem(privateKey);

  // Concatenate all remaining certificates as the CA chain
  const caCerts = validCertBags
    .filter((_, idx) => idx !== leafIndex)
    .map((bag) => forge.pki.certificateToPem(bag.cert));
  const caPem = caCerts.join('\n');

  return { certPem, keyPem, caPem };
}
